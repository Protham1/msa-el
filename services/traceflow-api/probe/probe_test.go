package probe

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeDialer struct {
	mu    sync.Mutex
	calls map[string]int
	errs  map[string]error
	delay time.Duration
}

func newFakeDialer() *fakeDialer {
	return &fakeDialer{
		calls: make(map[string]int),
		errs:  make(map[string]error),
	}
}

func (f *fakeDialer) dial(ctx context.Context, address string) error {
	f.mu.Lock()
	f.calls[address]++
	err := f.errs[address]
	delay := f.delay
	f.mu.Unlock()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (f *fakeDialer) callCount(address string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[address]
}

func TestProbeReportsReachability(t *testing.T) {
	dialer := newFakeDialer()
	dialer.errs["payment-service:8083"] = errors.New("connection refused")

	prober := New([]Target{
		{Name: "auth-service", Address: "auth-service:8081"},
		{Name: "payment-service", Address: "payment-service:8083"},
	}, time.Second, time.Minute)
	prober.dial = dialer.dial

	statuses := prober.Probe(context.Background())

	if len(statuses) != 2 {
		t.Fatalf("len(statuses) = %d, want 2", len(statuses))
	}
	if got := statuses["auth-service"]; got != StatusHealthy {
		t.Errorf("auth-service = %q, want %q", got, StatusHealthy)
	}
	if got := statuses["payment-service"]; got != StatusDegraded {
		t.Errorf("payment-service = %q, want %q", got, StatusDegraded)
	}
	if got := dialer.callCount("auth-service:8081"); got != 1 {
		t.Errorf("auth dial count = %d, want 1", got)
	}
}

func TestProbeCachesWithinTTL(t *testing.T) {
	dialer := newFakeDialer()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	prober := New([]Target{{Name: "gateway", Address: "gateway:8080"}}, time.Second, 5*time.Second)
	prober.dial = dialer.dial
	prober.now = func() time.Time { return now }

	prober.Probe(context.Background())
	prober.Probe(context.Background())
	if got := dialer.callCount("gateway:8080"); got != 1 {
		t.Fatalf("dial count inside TTL = %d, want 1", got)
	}

	now = now.Add(4 * time.Second)
	prober.Probe(context.Background())
	if got := dialer.callCount("gateway:8080"); got != 1 {
		t.Fatalf("dial count after 4s = %d, want 1", got)
	}

	now = now.Add(2 * time.Second)
	prober.Probe(context.Background())
	if got := dialer.callCount("gateway:8080"); got != 2 {
		t.Fatalf("dial count after TTL = %d, want 2", got)
	}
}

func TestProbeTimeoutMarksDegraded(t *testing.T) {
	dialer := newFakeDialer()
	dialer.delay = time.Second

	prober := New([]Target{{Name: "slow", Address: "slow:9000"}}, 25*time.Millisecond, time.Minute)
	prober.dial = dialer.dial

	started := time.Now()
	statuses := prober.Probe(context.Background())
	elapsed := time.Since(started)

	if got := statuses["slow"]; got != StatusDegraded {
		t.Errorf("slow = %q, want %q", got, StatusDegraded)
	}
	if elapsed > 500*time.Millisecond {
		t.Errorf("probe took %v, want it bounded by the 25ms timeout", elapsed)
	}
}

func TestProbeIgnoresCallerCancellation(t *testing.T) {
	dialer := newFakeDialer()
	dialer.delay = 20 * time.Millisecond

	prober := New([]Target{{Name: "gateway", Address: "gateway:8080"}}, time.Second, time.Minute)
	prober.dial = dialer.dial

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	statuses := prober.Probe(ctx)
	if got := statuses["gateway"]; got != StatusHealthy {
		t.Errorf("gateway = %q, want %q despite canceled caller context", got, StatusHealthy)
	}

	prober.Probe(context.Background())
	if got := dialer.callCount("gateway:8080"); got != 1 {
		t.Errorf("dial count = %d, want 1 (cache should be populated)", got)
	}
}

func TestProbeReturnsCopy(t *testing.T) {
	prober := New([]Target{{Name: "gateway", Address: "gateway:8080"}}, time.Second, time.Minute)
	prober.dial = newFakeDialer().dial

	first := prober.Probe(context.Background())
	first["gateway"] = StatusDegraded

	second := prober.Probe(context.Background())
	if got := second["gateway"]; got != StatusHealthy {
		t.Errorf("gateway = %q, want cached %q after caller mutation", got, StatusHealthy)
	}
}

func TestProbeConcurrentCallersShareOneRound(t *testing.T) {
	dialer := newFakeDialer()
	dialer.delay = 30 * time.Millisecond

	prober := New([]Target{{Name: "gateway", Address: "gateway:8080"}}, time.Second, time.Minute)
	prober.dial = dialer.dial

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := prober.Probe(context.Background())["gateway"]; got != StatusHealthy {
				t.Errorf("gateway = %q, want %q", got, StatusHealthy)
			}
		}()
	}
	wg.Wait()

	if got := dialer.callCount("gateway:8080"); got != 1 {
		t.Errorf("dial count = %d, want 1 across concurrent callers", got)
	}
}

func TestProbeWithoutTargets(t *testing.T) {
	statuses := New(nil, time.Second, time.Minute).Probe(context.Background())
	if len(statuses) != 0 {
		t.Errorf("len(statuses) = %d, want 0", len(statuses))
	}
}

func TestAddressFromURL(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "host and port", raw: "http://gateway:8080", want: "gateway:8080"},
		{name: "trailing slash", raw: "http://localhost:8081/", want: "localhost:8081"},
		{name: "surrounding spaces", raw: "  http://auth-service:8081  ", want: "auth-service:8081"},
		{name: "ipv6", raw: "https://[::1]:8443", want: "[::1]:8443"},
		{name: "missing port", raw: "http://gateway", wantErr: true},
		{name: "missing scheme", raw: "gateway:8080", wantErr: true},
		{name: "empty", raw: "", wantErr: true},
		{name: "empty host", raw: "http://:8080", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := AddressFromURL(test.raw)
			if test.wantErr {
				if err == nil {
					t.Fatalf("AddressFromURL(%q) = %q, want error", test.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("AddressFromURL(%q) error = %v", test.raw, err)
			}
			if got != test.want {
				t.Errorf("AddressFromURL(%q) = %q, want %q", test.raw, got, test.want)
			}
		})
	}
}
