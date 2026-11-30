package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestShouldTraceServerRequest(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
		want   bool
	}{
		{name: "checkout", method: http.MethodPost, path: "/api/demo/checkout", want: true},
		{name: "checkout preflight", method: http.MethodOptions, path: "/api/demo/checkout", want: false},
		{name: "refund", method: http.MethodPost, path: "/api/demo/refund", want: true},
		{name: "refund preflight", method: http.MethodOptions, path: "/api/demo/refund", want: false},
		{name: "refund GET", method: http.MethodGet, path: "/api/demo/refund", want: false},
		{name: "scenario run", method: http.MethodPost, path: "/api/demo/scenarios/slow-payment/run", want: false},
		{name: "seed", method: http.MethodPost, path: "/api/demo/seed", want: false},
		{name: "overview", method: http.MethodGet, path: "/api/overview", want: false},
		{name: "demo config", method: http.MethodPut, path: "/api/demo/config", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			if got := shouldTraceServerRequest(request); got != test.want {
				t.Errorf("shouldTraceServerRequest() = %t, want %t", got, test.want)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestOutboundTransportSkipsConfigSpans(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() {
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown tracer provider: %v", err)
		}
	})

	transport := otelhttp.NewTransport(
		roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       http.NoBody,
			}, nil
		}),
		otelhttp.WithFilter(shouldTraceOutboundRequest),
		otelhttp.WithTracerProvider(provider),
	)
	client := &http.Client{Transport: transport}

	send := func(method, endpoint string) {
		t.Helper()
		request, err := http.NewRequestWithContext(context.Background(), method, endpoint, nil)
		if err != nil {
			t.Fatalf("create request: %v", err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("request %s: %v", endpoint, err)
		}
		response.Body.Close()
	}

	send(http.MethodGet, "http://auth-service:8081/config")
	send(http.MethodPost, "http://auth-service:8081/config")
	send(http.MethodGet, "http://payment-service:8083/config")
	send(http.MethodPost, "http://payment-service:8083/config")
	send(http.MethodGet, "http://inventory-service:8084/config")
	if spans := recorder.Ended(); len(spans) != 0 {
		t.Fatalf("config requests created %d spans, want 0", len(spans))
	}

	send(http.MethodPost, "http://gateway:8080/checkout")
	send(http.MethodPost, "http://gateway:8080/refund")
	if spans := recorder.Ended(); len(spans) != 2 {
		t.Fatalf("demo flow requests created %d spans, want 2", len(spans))
	}
}
