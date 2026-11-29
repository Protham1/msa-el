package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
)

const (
	defaultDelayMs = 100
	maxDelayMs     = 10000
	maxRequestBody = 1 << 20
)

var (
	mu        sync.RWMutex
	delayMs   = defaultDelayMs
	failureOn bool
)

func init() {
	if v := strings.TrimSpace(os.Getenv("AUTH_DELAY_MS")); v != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil || parsed < 0 || parsed > maxDelayMs {
			log.Printf("ignoring invalid AUTH_DELAY_MS=%q: must be an integer between 0 and %d", v, maxDelayMs)
		} else {
			delayMs = parsed
		}
	}
	if v := strings.TrimSpace(os.Getenv("AUTH_FAILURE")); v != "" {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			log.Printf("ignoring invalid AUTH_FAILURE=%q: must be true or false", v)
		} else {
			failureOn = parsed
		}
	}
}

func main() {

	ctx := context.Background()

	tp, err := initTracer(ctx)
	if err != nil {
		panic(err)
	}

	defer tp.Shutdown(ctx)

	otel.SetTracerProvider(tp)

	otel.SetTextMapPropagator(
		propagation.TraceContext{},
	)

	mux := newMux()

	handler := otelhttp.NewHandler(
		mux,
		"auth.server",
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/health" && r.URL.Path != "/config"
		}),
	)

	fmt.Println("Auth Service running on :8081")

	http.ListenAndServe(":8081", handler)
}

func newMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", health)
	mux.HandleFunc("/config", config)
	mux.HandleFunc("/validate", validate)
	return mux
}

func health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "auth-service"})
}

func config(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		mu.RLock()
		response := map[string]any{"delayMs": delayMs, "failure": failureOn}
		mu.RUnlock()
		writeJSON(w, http.StatusOK, response)

	case http.MethodPost:
		var input struct {
			DelayMs *int  `json:"delayMs"`
			Failure *bool `json:"failure"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBody))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid config"})
			return
		}
		if input.DelayMs != nil && (*input.DelayMs < 0 || *input.DelayMs > maxDelayMs) {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("delayMs must be between 0 and %d", maxDelayMs),
			})
			return
		}

		mu.Lock()
		if input.DelayMs != nil {
			delayMs = *input.DelayMs
		}
		if input.Failure != nil {
			failureOn = *input.Failure
		}
		updatedDelay := delayMs
		updatedFailure := failureOn
		mu.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "updated",
			"delayMs": updatedDelay,
			"failure": updatedFailure,
		})

	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func validate(w http.ResponseWriter, r *http.Request) {
	tracer := otel.Tracer("auth-service")

	_, span := tracer.Start(r.Context(), "auth.validate")
	defer span.End()

	mu.RLock()
	currentDelay := delayMs
	currentFailure := failureOn
	mu.RUnlock()

	span.SetAttributes(
		attribute.Int("auth.delay_ms", currentDelay),
		attribute.Bool("auth.failure", currentFailure),
	)

	// Apply the simulated processing delay, but abandon it if the caller goes away.
	if currentDelay > 0 {
		select {
		case <-time.After(time.Duration(currentDelay) * time.Millisecond):
		case <-r.Context().Done():
			span.SetStatus(codes.Error, "authentication canceled")
			span.RecordError(r.Context().Err())
			return
		}
	}

	if currentFailure {
		err := fmt.Errorf("simulated authentication failure")
		span.SetAttributes(attribute.String("auth.result", "failed"))
		span.SetStatus(codes.Error, err.Error())
		span.RecordError(err)
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error":   "auth_failed",
			"message": "authentication failed (simulated)",
		})
		return
	}

	span.SetAttributes(attribute.String("auth.result", "valid"))
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "valid",
		"message": "authentication successful",
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("write JSON response failed: %v", err)
	}
}
