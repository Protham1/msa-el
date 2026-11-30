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
	downstreamTimeout     = 10 * time.Second
	serverShutdownTimeout = 5 * time.Second
	tracerShutdownTimeout = 5 * time.Second
)

type serviceResult struct {
	name       string
	statusCode int
	body       []byte
	err        error
}

func main() {
	if err := run(); err != nil {
		log.Fatalf("order-service: %v", err)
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
			log.Printf("order-service: shutdown tracer provider: %v", err)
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

	paymentURL := os.Getenv("PAYMENT_SERVICE_URL")
	if paymentURL == "" {
		paymentURL = "http://localhost:8083"
	}

	inventoryURL := os.Getenv("INVENTORY_SERVICE_URL")
	if inventoryURL == "" {
		inventoryURL = "http://localhost:8084"
	}

	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "order-service"})
	})

	mux.HandleFunc("POST /orders", func(w http.ResponseWriter, r *http.Request) {

		tracer := otel.Tracer("order-service")

		ctx, span := tracer.Start(r.Context(), "order.process")
		defer span.End()

		// Default to failed; the success path overwrites the result once the
		// order is confirmed.
		span.SetAttributes(
			attribute.String("order.result", "failed"),
			attribute.Int("order.item_count", 2),
		)

		// Call Payment and Inventory concurrently. Both results are always
		// collected before responding so a fast failure cannot leave the
		// sibling request in flight.
		results := make(chan serviceResult, 2)

		go func() {
			results <- callDownstream(ctx, client, "payment", paymentURL+"/charge")
		}()

		go func() {
			results <- callDownstream(ctx, client, "inventory", inventoryURL+"/check")
		}()

		var paymentResult, inventoryResult serviceResult
		for i := 0; i < 2; i++ {
			result := <-results
			if result.name == "payment" {
				paymentResult = result
			} else {
				inventoryResult = result
			}
		}

		// A zero status means the request never reached the service, so only
		// record statuses for downstreams that actually answered.
		if paymentResult.statusCode != 0 {
			span.SetAttributes(attribute.Int("order.payment_status", paymentResult.statusCode))
		}
		if inventoryResult.statusCode != 0 {
			span.SetAttributes(attribute.Int("order.inventory_status", inventoryResult.statusCode))
		}

		if paymentResult.err != nil || inventoryResult.err != nil {
			failed := paymentResult
			if failed.err == nil {
				failed = inventoryResult
			}

			err := fmt.Errorf("%s service call failed: %w", failed.name, failed.err)
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"error":   fmt.Sprintf("%s service unavailable", failed.name),
				"details": failed.err.Error(),
			})
			return
		}

		// Prefer payment when both downstreams fail so the response is deterministic.
		for _, result := range []serviceResult{paymentResult, inventoryResult} {
			if result.statusCode == http.StatusOK {
				continue
			}

			err := fmt.Errorf("%s returned status %d", result.name, result.statusCode)
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(result.statusCode)
			if _, err := w.Write(result.body); err != nil {
				log.Printf("order-service: write downstream response: %v", err)
			}
			return
		}

		orderID := fmt.Sprintf("ORD-%d", time.Now().UnixMilli())
		span.SetAttributes(
			attribute.String("order.id", orderID),
			attribute.String("order.result", "confirmed"),
		)
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":    "confirmed",
			"orderId":   orderID,
			"payment":   map[string]string{"status": "charged"},
			"inventory": map[string]string{"status": "reserved"},
		})
	})

	mux.HandleFunc("POST /refund", func(w http.ResponseWriter, r *http.Request) {

		tracer := otel.Tracer("order-service")

		ctx, span := tracer.Start(r.Context(), "order.refund")
		defer span.End()

		// Default to failed; the success path overwrites the result once the
		// refund is confirmed.
		span.SetAttributes(attribute.String("order.refund_result", "failed"))

		result := callDownstream(ctx, client, "payment", paymentURL+"/refund")

		// A zero status means the request never reached the service, so only
		// record a status for a downstream that actually answered.
		if result.statusCode != 0 {
			span.SetAttributes(attribute.Int("order.payment_status", result.statusCode))
		}

		if result.err != nil {
			err := fmt.Errorf("payment service call failed: %w", result.err)
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"error":   "payment service unavailable",
				"details": result.err.Error(),
			})
			return
		}

		if result.statusCode != http.StatusOK {
			err := fmt.Errorf("payment refund returned status %d", result.statusCode)
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(result.statusCode)
			if _, err := w.Write(result.body); err != nil {
				log.Printf("order-service: write downstream response: %v", err)
			}
			return
		}

		var paymentResult map[string]interface{}
		if err := json.Unmarshal(result.body, &paymentResult); err != nil {
			decodeErr := fmt.Errorf("decode payment refund response: %w", err)
			span.SetStatus(codes.Error, decodeErr.Error())
			span.RecordError(decodeErr)
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"error":   "invalid payment refund response",
				"details": decodeErr.Error(),
			})
			return
		}

		paymentStatus, _ := paymentResult["status"].(string)
		if paymentStatus == "" {
			paymentStatus = "unknown"
		}

		orderID := fmt.Sprintf("ORD-%d", time.Now().UnixMilli())
		span.SetAttributes(
			attribute.String("order.refund_result", "refunded"),
			attribute.String("order.refund_status", paymentStatus),
			attribute.String("order.id", orderID),
		)
		if refundID, ok := paymentResult["refundId"].(string); ok && refundID != "" {
			span.SetAttributes(attribute.String("order.refund_id", refundID))
		}

		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":  "refunded",
			"orderId": orderID,
			"payment": paymentResult,
		})
	})

	handler := otelhttp.NewHandler(
		mux,
		"order.server",
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/health" && r.URL.Path != "/config"
		}),
	)

	server := &http.Server{
		Addr:              ":8082",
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
		log.Printf("order-service: shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("order-service: shutdown server: %v", err)
		}
	}()

	log.Printf("Order Service running on :8082")

	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("listen and serve: %w", err)
	}

	<-shutdownDone
	return nil
}

func callDownstream(ctx context.Context, client *http.Client, name, url string) serviceResult {
	reqCtx, cancel := context.WithTimeout(ctx, downstreamTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, nil)
	if err != nil {
		return serviceResult{name: name, err: err}
	}

	resp, err := client.Do(req)
	if err != nil {
		return serviceResult{name: name, err: err}
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return serviceResult{name: name, err: fmt.Errorf("read %s response: %w", name, err)}
	}

	return serviceResult{name: name, statusCode: resp.StatusCode, body: body}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("order-service: write JSON response: %v", err)
	}
}
