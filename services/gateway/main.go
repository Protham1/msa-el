package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
)

const (
	maxResponseBody       = 1 << 20
	serverShutdownTimeout = 5 * time.Second
	tracerShutdownTimeout = 5 * time.Second
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("gateway: %v", err)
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
			log.Printf("gateway: shutdown tracer provider: %v", err)
		}
	}()

	otel.SetTracerProvider(tp)

	otel.SetTextMapPropagator(
		propagation.TraceContext{},
	)

	client := &http.Client{
		Transport: otelhttp.NewTransport(http.DefaultTransport),
		Timeout:   30 * time.Second,
	}

	authURL := os.Getenv("AUTH_SERVICE_URL")
	if authURL == "" {
		authURL = "http://localhost:8081"
	}

	orderURL := os.Getenv("ORDER_SERVICE_URL")
	if orderURL == "" {
		orderURL = "http://localhost:8082"
	}

	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "gateway"})
	})

	mux.HandleFunc("POST /checkout", func(w http.ResponseWriter, r *http.Request) {

		tracer := otel.Tracer("gateway")

		ctx, span := tracer.Start(r.Context(), "checkout.process")
		defer span.End()

		// Default to unavailable; each outcome path updates the result once it
		// is known so every checkout span explains how far it got.
		span.SetAttributes(attribute.String("checkout.result", "unavailable"))

		// Step 1: Call Auth service
		authReq, err := http.NewRequestWithContext(
			ctx,
			http.MethodPost,
			authURL+"/validate",
			nil,
		)

		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{
				"error":   "failed to create auth request",
				"details": err.Error(),
			})
			return
		}

		authResp, err := client.Do(authReq)
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"error":   "auth service unavailable",
				"details": err.Error(),
			})
			return
		}
		defer authResp.Body.Close()

		span.SetAttributes(attribute.Int("checkout.auth_status", authResp.StatusCode))

		// Drain the body so the connection can be reused.
		if _, err := io.ReadAll(io.LimitReader(authResp.Body, maxResponseBody)); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"error":   "auth service unavailable",
				"details": err.Error(),
			})
			return
		}

		if authResp.StatusCode != http.StatusOK {
			err := fmt.Errorf("auth validation failed with status %d", authResp.StatusCode)
			span.SetAttributes(attribute.String("checkout.result", "auth_failed"))
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication failed"})
			return
		}

		// Step 2: Call Order service
		orderReq, err := http.NewRequestWithContext(
			ctx,
			http.MethodPost,
			orderURL+"/orders",
			nil,
		)

		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{
				"error":   "failed to create order request",
				"details": err.Error(),
			})
			return
		}

		orderResp, err := client.Do(orderReq)
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"error":   "order service unavailable",
				"details": err.Error(),
			})
			return
		}
		defer orderResp.Body.Close()

		span.SetAttributes(attribute.Int("checkout.order_status", orderResp.StatusCode))

		orderBody, err := io.ReadAll(io.LimitReader(orderResp.Body, maxResponseBody))
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"error":   "order service unavailable",
				"details": err.Error(),
			})
			return
		}

		if orderResp.StatusCode != http.StatusOK {
			err := fmt.Errorf("order processing failed with status %d", orderResp.StatusCode)
			span.SetAttributes(attribute.String("checkout.result", "order_failed"))
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(orderResp.StatusCode)
			if _, err := w.Write(orderBody); err != nil {
				log.Printf("gateway: write order response: %v", err)
			}
			return
		}

		// Return success with order response
		var orderResult map[string]interface{}
		if err := json.Unmarshal(orderBody, &orderResult); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"error":   "order service unavailable",
				"details": err.Error(),
			})
			return
		}

		span.SetAttributes(attribute.String("checkout.result", "success"))
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":  "success",
			"message": "checkout completed",
			"order":   orderResult,
		})
	})

	mux.HandleFunc("POST /refund", func(w http.ResponseWriter, r *http.Request) {

		tracer := otel.Tracer("gateway")

		ctx, span := tracer.Start(r.Context(), "refund.process")
		defer span.End()

		// Default to unavailable; each outcome path updates the result once it
		// is known so every refund span explains how far it got.
		span.SetAttributes(attribute.String("refund.result", "unavailable"))

		refundReq, err := http.NewRequestWithContext(
			ctx,
			http.MethodPost,
			orderURL+"/refund",
			nil,
		)

		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{
				"error":   "failed to create order request",
				"details": err.Error(),
			})
			return
		}

		orderResp, err := client.Do(refundReq)
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"error":   "order service unavailable",
				"details": err.Error(),
			})
			return
		}
		defer orderResp.Body.Close()

		span.SetAttributes(attribute.Int("refund.order_status", orderResp.StatusCode))

		orderBody, err := io.ReadAll(io.LimitReader(orderResp.Body, maxResponseBody))
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"error":   "order service unavailable",
				"details": err.Error(),
			})
			return
		}

		if orderResp.StatusCode != http.StatusOK {
			err := fmt.Errorf("refund processing failed with status %d", orderResp.StatusCode)
			span.SetAttributes(attribute.String("refund.result", "order_failed"))
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(orderResp.StatusCode)
			if _, err := w.Write(orderBody); err != nil {
				log.Printf("gateway: write order response: %v", err)
			}
			return
		}

		span.SetAttributes(attribute.String("refund.result", "success"))
		writeJSON(w, http.StatusOK, map[string]string{
			"status":  "refunded",
			"message": "refund completed",
		})
	})

	handler := otelhttp.NewHandler(
		mux,
		"gateway.server",
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/health" && r.URL.Path != "/config"
		}),
	)

	server := &http.Server{
		Addr:              ":8080",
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
		log.Printf("gateway: shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("gateway: shutdown server: %v", err)
		}
	}()

	log.Printf("Gateway running on :8080")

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
		log.Printf("gateway: write JSON response: %v", err)
	}
}
