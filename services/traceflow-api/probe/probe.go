// Package probe reports TCP reachability for TraceFlow services.
//
// Probes are deliberately TCP connects rather than HTTP /health requests: the
// five business services trace every incoming request, so polling /health would
// add health spans to Jaeger. A TCP dial confirms that the port accepts
// connections and creates no telemetry.
package probe

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultTimeout bounds a single TCP connect attempt.
	DefaultTimeout = 750 * time.Millisecond
	// DefaultCacheTTL is how long one probe round is reused.
	DefaultCacheTTL = 5 * time.Second

	// StatusHealthy means the target accepted a TCP connection.
	StatusHealthy = "healthy"
	// StatusDegraded means the TCP connect failed or timed out.
	StatusDegraded = "degraded"
)

// Target is one service to probe.
type Target struct {
	// Name is the OTel service.name, for example "payment-service".
	Name string
	// Address is a dialable host:port.
	Address string
}

type dialFunc func(ctx context.Context, address string) error

// Prober periodically checks a fixed set of targets. It is safe for concurrent
// use; concurrent callers share one cached round.
type Prober struct {
	targets []Target
	timeout time.Duration
	ttl     time.Duration

	dial dialFunc
	now  func() time.Time

	mu      sync.Mutex
	cached  map[string]string
	expires time.Time
}

// New builds a prober. Non-positive timeout or ttl values fall back to the
// package defaults.
func New(targets []Target, timeout, ttl time.Duration) *Prober {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	return &Prober{
		targets: append([]Target(nil), targets...),
		timeout: timeout,
		ttl:     ttl,
		dial:    tcpDial,
		now:     time.Now,
	}
}

// Probe returns the reachability of every target, keyed by service name. The
// caller's context is intentionally ignored: each round runs on its own
// timeout so a canceled browser request cannot write a false "degraded" result
// into the shared cache.
func (p *Prober) Probe(_ context.Context) map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.cached != nil && p.now().Before(p.expires) {
		return cloneStatuses(p.cached)
	}

	statuses := make(map[string]string, len(p.targets))
	var wg sync.WaitGroup
	var statusMu sync.Mutex
	for _, target := range p.targets {
		wg.Add(1)
		go func(target Target) {
			defer wg.Done()
			status := StatusHealthy
			ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
			defer cancel()
			if err := p.dial(ctx, target.Address); err != nil {
				status = StatusDegraded
			}
			statusMu.Lock()
			statuses[target.Name] = status
			statusMu.Unlock()
		}(target)
	}
	wg.Wait()

	p.cached = statuses
	p.expires = p.now().Add(p.ttl)
	return cloneStatuses(statuses)
}

// AddressFromURL extracts a dialable host:port from a service URL. A missing
// port is rejected so misconfiguration fails at startup instead of showing
// every service as degraded.
func AddressFromURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("parse service URL %q: %w", raw, err)
	}
	if parsed.Scheme == "" || parsed.Host == "" || parsed.Hostname() == "" {
		return "", fmt.Errorf("service URL %q must include a scheme and host", raw)
	}
	if parsed.Port() == "" {
		return "", fmt.Errorf("service URL %q must include a port", raw)
	}
	return parsed.Host, nil
}

func tcpDial(ctx context.Context, address string) error {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	return conn.Close()
}

func cloneStatuses(source map[string]string) map[string]string {
	cloned := make(map[string]string, len(source))
	for name, status := range source {
		cloned[name] = status
	}
	return cloned
}
