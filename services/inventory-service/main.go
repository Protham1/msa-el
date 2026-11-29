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
)

const (
	maxDelayMs            = 10000
	maxRequestBody        = 1 << 20
	serverShutdownTimeout = 5 * time.Second
	tracerShutdownTimeout = 5 * time.Second
)

var (
	mu      sync.RWMutex
	delayMs int
)

func init() {
	if v := strings.TrimSpace(os.Getenv("INVENTORY_DELAY_MS")); v != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil || parsed < 0 || parsed > maxDelayMs {
			log.Printf("ignoring invalid INVENTORY_DELAY_MS=%q: must be an integer between 0 and %d", v, maxDelayMs)
		} else {
			delayMs = parsed
		}
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatalf("inventory-service: %v", err)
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
			log.Printf("inventory-service: shutdown tracer provider: %v", err)
		}
	}()

	otel.SetTracerProvider(tp)

	otel.SetTextMapPropagator(
		propagation.TraceContext{},
	)

	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "inventory-service"})
	})

	mux.HandleFunc("POST /check", func(w http.ResponseWriter, r *http.Request) {

		tracer := otel.Tracer("inventory-service")

		_, span := tracer.Start(r.Context(), "inventory.check")
		defer span.End()

		mu.RLock()
		currentDelay := delayMs
		mu.RUnlock()

		span.SetAttributes(
			attribute.String("inventory.status", "failed"),
			attribute.String("inventory.sku", "SKU-42"),
			attribute.Int("inventory.quantity", 1),
			attribute.Int("inventory.available", 42),
			attribute.Int("inventory.delay_ms", currentDelay),
		)

		// Apply simulated delay, but abandon it if the caller goes away.
		if currentDelay > 0 {
			select {
			case <-time.After(time.Duration(currentDelay) * time.Millisecond):
			case <-r.Context().Done():
				span.SetStatus(codes.Error, "inventory check canceled")
				span.RecordError(r.Context().Err())
				return
			}
		}

		span.SetAttributes(attribute.String("inventory.status", "reserved"))
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":    "in_stock",
			"message":   "inventory check passed",
			"available": 42,
		})
	})

	mux.HandleFunc("GET /config", func(w http.ResponseWriter, r *http.Request) {
		mu.RLock()
		currentDelay := delayMs
		mu.RUnlock()

		writeJSON(w, http.StatusOK, map[string]interface{}{
			"delayMs": currentDelay,
		})
	})

	mux.HandleFunc("POST /config", func(w http.ResponseWriter, r *http.Request) {
		var cfg struct {
			DelayMs *int `json:"delayMs"`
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
		mu.Unlock()

		writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
	})

	handler := otelhttp.NewHandler(
		mux,
		"inventory.server",
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/health" && r.URL.Path != "/config"
		}),
	)

	server := &http.Server{
		Addr:              ":8084",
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
		log.Printf("inventory-service: shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("inventory-service: shutdown server: %v", err)
		}
	}()

	log.Printf("Inventory Service running on :8084")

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
		log.Printf("inventory-service: write JSON response: %v", err)
	}
}
