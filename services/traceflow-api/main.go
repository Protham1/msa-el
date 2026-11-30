package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"traceflow/traceflow-api/handlers"
	"traceflow/traceflow-api/jaeger"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	provider, err := initTracer(ctx)
	if err != nil {
		log.Fatalf("initialize tracing: %v", err)
	}

	queryURL := envOr("JAEGER_QUERY_URL", "http://localhost:16686")
	jaegerClient, err := jaeger.NewClient(queryURL)
	if err != nil {
		log.Fatalf("configure Jaeger client: %v", err)
	}

	gatewayURL := envOr("GATEWAY_URL", "http://localhost:8080")
	authURL := envOr("AUTH_SERVICE_URL", "http://localhost:8081")
	orderURL := envOr("ORDER_SERVICE_URL", "http://localhost:8082")
	paymentURL := envOr("PAYMENT_SERVICE_URL", "http://localhost:8083")
	inventoryURL := envOr("INVENTORY_SERVICE_URL", "http://localhost:8084")
	urls := handlers.ServiceURLs{
		Gateway:   gatewayURL,
		Auth:      authURL,
		Order:     orderURL,
		Payment:   paymentURL,
		Inventory: inventoryURL,
	}
	for name, serviceURL := range map[string]string{
		"GATEWAY_URL":           gatewayURL,
		"AUTH_SERVICE_URL":      authURL,
		"ORDER_SERVICE_URL":     orderURL,
		"PAYMENT_SERVICE_URL":   paymentURL,
		"INVENTORY_SERVICE_URL": inventoryURL,
	} {
		if err := handlers.ValidateServiceURL(serviceURL); err != nil {
			log.Fatalf("%s: %v", name, err)
		}
	}

	outbound := &http.Client{
		Timeout: 30 * time.Second,
		Transport: otelhttp.NewTransport(
			http.DefaultTransport,
			otelhttp.WithFilter(shouldTraceOutboundRequest),
		),
	}
	api, err := handlers.New(jaegerClient, urls, outbound)
	if err != nil {
		log.Fatalf("configure API: %v", err)
	}
	handler := otelhttp.NewHandler(
		api.Handler(handlers.ParseAllowedOrigins(os.Getenv("CORS_ALLOWED_ORIGINS"))),
		"traceflow-api.server",
		otelhttp.WithFilter(shouldTraceServerRequest),
	)

	port := envOr("TRACEFLOW_API_PORT", "8090")
	if _, err := strconv.Atoi(port); err != nil {
		log.Fatalf("TRACEFLOW_API_PORT must be a port number, got %q", port)
	}
	server := &http.Server{
		Addr:              net.JoinHostPort("", port),
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      35 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		<-ctx.Done()
		// Stop the live traffic loop before draining the server so it cannot
		// outlive the process.
		api.Close()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("HTTP server shutdown failed: %v", err)
		}
	}()

	log.Printf("TraceFlow API listening on :%s (Jaeger: %s)", port, strings.TrimRight(queryURL, "/"))
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("HTTP server failed: %v", err)
	}
	if err := provider.Shutdown(context.Background()); err != nil {
		log.Printf("tracer provider shutdown failed: %v", err)
	}
}

// shouldTraceServerRequest limits server spans to demo checkout and refund
// requests. The CORS preflight for the same paths must not create a trace.
func shouldTraceServerRequest(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	return r.URL.Path == "/api/demo/checkout" || r.URL.Path == "/api/demo/refund"
}

// shouldTraceOutboundRequest keeps simulator control-plane calls out of the
// trace data. Checkout calls to the Gateway remain traced.
func shouldTraceOutboundRequest(r *http.Request) bool {
	return !strings.HasSuffix(r.URL.Path, "/config")
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
