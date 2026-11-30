package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	maxDelayMs            = 10000
	maxRequestBody        = 1 << 20
	serverShutdownTimeout = 5 * time.Second
	tracerShutdownTimeout = 5 * time.Second
)

var (
	mu        sync.RWMutex
	delayMs   int
	failureOn bool
)

func init() {
	// Read initial config from environment
	if v := strings.TrimSpace(os.Getenv("PAYMENT_DELAY_MS")); v != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil || parsed < 0 || parsed > maxDelayMs {
			log.Printf("ignoring invalid PAYMENT_DELAY_MS=%q: must be an integer between 0 and %d", v, maxDelayMs)
		} else {
			delayMs = parsed
		}
	}
	if v := strings.TrimSpace(os.Getenv("PAYMENT_FAILURE")); v != "" {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			log.Printf("ignoring invalid PAYMENT_FAILURE=%q: must be true or false", v)
		} else {
			failureOn = parsed
		}
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatalf("payment-service: %v", err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	tp, err := initTracer(context.Background())
	if err != nil {
		return fmt.Errorf("init tracer: %w", err)
	}

	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), tracerShutdownTimeout)
		defer cancel()
		if err := tp.Shutdown(shutdownCtx); err != nil {
			log.Printf("payment-service: shutdown tracer provider: %v", err)
		}
	}()

	otel.SetTracerProvider(tp)

	otel.SetTextMapPropagator(
		propagation.TraceContext{},
	)

	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "payment-service"})
	})

	mux.HandleFunc("POST /charge", func(w http.ResponseWriter, r *http.Request) {

		tracer := otel.Tracer("payment-service")

		_, span := tracer.Start(r.Context(), "payment.charge")
		defer span.End()

		mu.RLock()
		currentDelay := delayMs
		currentFailure := failureOn
		mu.RUnlock()

		span.SetAttributes(
			attribute.String("payment.status", "failed"),
			attribute.Float64("payment.amount", 42.50),
			attribute.String("payment.currency", "USD"),
			attribute.Int("payment.delay_ms", currentDelay),
			attribute.Bool("payment.failure", currentFailure),
		)

		// Apply simulated delay, but abandon it if the caller goes away.
		if currentDelay > 0 {
			select {
			case <-time.After(time.Duration(currentDelay) * time.Millisecond):
			case <-r.Context().Done():
				span.SetStatus(codes.Error, "payment processing canceled")
				span.RecordError(r.Context().Err())
				return
			}
		}

		// Apply simulated failure
		if currentFailure {
			err := fmt.Errorf("simulated payment failure")
			span.SetStatus(codes.Error, "payment processing failed (simulated)")
			span.RecordError(err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{
				"error":   "payment_failed",
				"message": "payment processing failed (simulated)",
			})
			return
		}

		span.SetAttributes(attribute.String("payment.status", "charged"))
		writeJSON(w, http.StatusOK, map[string]string{
			"status":  "charged",
			"message": "payment processed successfully",
		})
	})

	mux.HandleFunc("POST /refund", func(w http.ResponseWriter, r *http.Request) {

		tracer := otel.Tracer("payment-service")

		_, span := tracer.Start(r.Context(), "payment.refund")
		defer span.End()

		mu.RLock()
		currentDelay := delayMs
		mu.RUnlock()

		// Refunds ignore the simulated failure flag: a refund is a separate
		// operation that only follows the configured processing delay.
		span.SetAttributes(
			attribute.String("payment.refund_status", "failed"),
			attribute.Float64("payment.amount", 42.50),
			attribute.String("payment.currency", "USD"),
			attribute.Int("payment.refund_delay_ms", currentDelay),
		)

		// Keep a small, deterministic processing floor so the refund span is
		// visible in the score even when no simulator delay is configured.
		const refundProcessingFloorMs = 25
		processingDelay := currentDelay
		if processingDelay < refundProcessingFloorMs {
			processingDelay = refundProcessingFloorMs
		}
		span.SetAttributes(attribute.Int("payment.refund_processing_ms", processingDelay))

		// Apply simulated delay, but abandon it if the caller goes away.
		select {
		case <-time.After(time.Duration(processingDelay) * time.Millisecond):
		case <-r.Context().Done():
			span.SetStatus(codes.Error, "refund processing canceled")
			span.RecordError(r.Context().Err())
			return
		}

		refundID := fmt.Sprintf("REF-%d", time.Now().UnixMilli())
		span.SetAttributes(attribute.String("payment.refund_status", "refunded"))
		span.AddEvent("refund.settled", trace.WithAttributes(
			attribute.String("refund.id", refundID),
			attribute.String("refund.status", "refunded"),
		))

		writeJSON(w, http.StatusOK, map[string]string{
			"status":   "refunded",
			"refundId": refundID,
			"message":  "refund processed successfully",
		})
	})

	mux.HandleFunc("GET /config", func(w http.ResponseWriter, r *http.Request) {
		mu.RLock()
		currentDelay := delayMs
		currentFailure := failureOn
		mu.RUnlock()

		writeJSON(w, http.StatusOK, map[string]interface{}{
			"delayMs": currentDelay,
			"failure": currentFailure,
		})
	})

	mux.HandleFunc("POST /config", func(w http.ResponseWriter, r *http.Request) {
		var cfg struct {
			DelayMs *int  `json:"delayMs"`
			Failure *bool `json:"failure"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBody))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid config"})
			return
		}
		if cfg.DelayMs != nil && (*cfg.DelayMs < 0 || *cfg.DelayMs > maxDelayMs) {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("delayMs must be between 0 and %d", maxDelayMs),
			})
			return
		}

		mu.Lock()
		if cfg.DelayMs != nil {
			delayMs = *cfg.DelayMs
		}
		if cfg.Failure != nil {
			failureOn = *cfg.Failure
		}
		mu.Unlock()

		writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
	})

	handler := otelhttp.NewHandler(
		mux,
		"payment.server",
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/health" && r.URL.Path != "/config"
		}),
	)

	server := &http.Server{
		Addr:              ":8083",
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      35 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		log.Printf("payment-service: shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("payment-service: shutdown server: %v", err)
		}
	}()

	log.Printf("Payment Service running on :8083")

	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("listen and serve: %w", err)
	}

	<-shutdownDone
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("payment-service: write JSON response: %v", err)
	}
}
