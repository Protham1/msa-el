package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"traceflow/traceflow-api/models"
)

const (
	defaultTrafficRate     = 1.0
	defaultTrafficDuration = 60
	minTrafficRate         = 0.2
	maxTrafficRate         = 5.0
	minTrafficDuration     = 10
	maxTrafficDuration     = 900
	maxTrafficErrorLength  = 200
	trafficStopTimeout     = 5 * time.Second
)

var errTrafficAlreadyRunning = errors.New("traffic generator is already running")

// trafficCheckout performs one checkout on behalf of the generator. Tests
// replace it with a fake so the loop never touches the network.
type trafficCheckout func(context.Context, string, string) (models.CheckoutResult, error)

// trafficController owns the bounded live-traffic loop. Every field is guarded
// by mu: HTTP handlers read snapshots while the background loop records
// outcomes.
type trafficController struct {
	mu sync.Mutex

	checkout     trafficCheckout
	tickInterval func(ratePerSecond float64) time.Duration

	running         bool
	ratePerSecond   float64
	durationSeconds int
	startedAt       time.Time
	stopsAt         time.Time
	generated       int
	failed          int
	lastError       string
	cancel          context.CancelFunc
	done            chan struct{}
}

func newTrafficController(checkout trafficCheckout) *trafficController {
	return &trafficController{
		checkout:        checkout,
		tickInterval:    defaultTrafficTickInterval,
		ratePerSecond:   defaultTrafficRate,
		durationSeconds: defaultTrafficDuration,
	}
}

func defaultTrafficTickInterval(ratePerSecond float64) time.Duration {
	return time.Duration(float64(time.Second) / ratePerSecond)
}

// trafficController returns the generator shared by every traffic request,
// creating it lazily for APIs built directly in tests.
func (a *API) trafficController() *trafficController {
	a.trafficMu.Lock()
	defer a.trafficMu.Unlock()
	if a.traffic == nil {
		a.traffic = newTrafficController(a.performCheckout)
	}
	return a.traffic
}

// Close stops the live traffic generator so its loop cannot outlive the
// process. It is safe to call multiple times.
func (a *API) Close() {
	a.trafficController().Stop()
}

func (a *API) getTraffic(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.trafficController().Snapshot())
}

func (a *API) startTraffic(w http.ResponseWriter, r *http.Request) {
	ratePerSecond, durationSeconds, err := parseTrafficRequest(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	status, err := a.trafficController().Start(ratePerSecond, durationSeconds)
	if errors.Is(err, errTrafficAlreadyRunning) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		log.Printf("start traffic generator: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not start traffic generator"})
		return
	}
	writeJSON(w, http.StatusAccepted, status)
}

// stopTraffic stops the generator and waits for the loop to exit. A stop with
// nothing running is a successful no-op.
func (a *API) stopTraffic(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.trafficController().Stop())
}

type trafficRequest struct {
	RatePerSecond   *float64 `json:"ratePerSecond"`
	DurationSeconds *int     `json:"durationSeconds"`
}

// parseTrafficRequest applies the defaults and validates the optional request
// fields. An empty body is equivalent to an empty object.
func parseTrafficRequest(r *http.Request) (float64, int, error) {
	ratePerSecond := float64(defaultTrafficRate)
	durationSeconds := defaultTrafficDuration

	if r.Body != nil {
		decoder := json.NewDecoder(io.LimitReader(r.Body, maxRequestBody))
		decoder.DisallowUnknownFields()
		var input trafficRequest
		if err := decoder.Decode(&input); err != nil && !errors.Is(err, io.EOF) {
			return 0, 0, fmt.Errorf("invalid traffic request: %w", err)
		}
		if err := ensureJSONEOF(decoder); err != nil {
			return 0, 0, errors.New("request must contain one JSON object")
		}
		if input.RatePerSecond != nil {
			ratePerSecond = *input.RatePerSecond
		}
		if input.DurationSeconds != nil {
			durationSeconds = *input.DurationSeconds
		}
	}

	if math.IsNaN(ratePerSecond) || math.IsInf(ratePerSecond, 0) ||
		ratePerSecond < minTrafficRate || ratePerSecond > maxTrafficRate {
		return 0, 0, fmt.Errorf("ratePerSecond must be between %g and %g", minTrafficRate, maxTrafficRate)
	}
	if durationSeconds < minTrafficDuration || durationSeconds > maxTrafficDuration {
		return 0, 0, fmt.Errorf("durationSeconds must be between %d and %d", minTrafficDuration, maxTrafficDuration)
	}
	return ratePerSecond, durationSeconds, nil
}

// Start launches a new generation run with the requested public bounds.
func (c *trafficController) Start(ratePerSecond float64, durationSeconds int) (models.TrafficStatus, error) {
	return c.start(ratePerSecond, durationSeconds, time.Duration(durationSeconds)*time.Second)
}

// start is Start with an internal lifetime so tests can exercise natural
// completion without waiting for the minimum 10 s duration.
func (c *trafficController) start(ratePerSecond float64, durationSeconds int, lifetime time.Duration) (models.TrafficStatus, error) {
	c.mu.Lock()
	if c.running {
		status := c.statusLocked()
		c.mu.Unlock()
		return status, errTrafficAlreadyRunning
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	now := time.Now()
	c.running = true
	c.ratePerSecond = ratePerSecond
	c.durationSeconds = durationSeconds
	c.startedAt = now
	c.stopsAt = now.Add(lifetime)
	c.generated = 0
	c.failed = 0
	c.lastError = ""
	c.cancel = cancel
	c.done = done
	status := c.statusLocked()
	interval := c.tickInterval(ratePerSecond)
	checkout := c.checkout
	c.mu.Unlock()

	go func() {
		defer cancel()
		c.run(ctx, checkout, interval, lifetime, done)
	}()
	return status, nil
}

// run performs checkouts sequentially on a ticker until the duration elapses
// or the context is canceled. It never starts a second checkout before the
// previous one returns.
func (c *trafficController) run(ctx context.Context, checkout trafficCheckout, interval, lifetime time.Duration, done chan struct{}) {
	defer func() {
		c.mu.Lock()
		c.running = false
		c.cancel = nil
		c.mu.Unlock()
		close(done)
	}()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	deadline := time.NewTimer(lifetime)
	defer deadline.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-ticker.C:
			result, err := checkout(ctx, "live", "traffic")
			if ctx.Err() != nil {
				// Stop canceled the in-flight request; that error describes
				// the shutdown, not generated traffic.
				return
			}
			c.record(result, err)
		}
	}
}

// record counts one checkout attempt. generated includes failures so it always
// matches the number of attempts made; failed is the error subset.
func (c *trafficController) record(result models.CheckoutResult, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.generated++
	if err == nil && result.Success {
		return
	}
	c.failed++
	message := strings.TrimSpace(result.Error)
	if message == "" && err != nil {
		message = strings.TrimSpace(err.Error())
	}
	if message == "" {
		message = "checkout failed"
	}
	c.lastError = truncateTrafficError(message)
}

// Stop cancels the loop and waits briefly for it to exit. Calling Stop when no
// run is active returns the current snapshot.
func (c *trafficController) Stop() models.TrafficStatus {
	c.mu.Lock()
	if !c.running {
		status := c.statusLocked()
		c.mu.Unlock()
		return status
	}
	cancel := c.cancel
	done := c.done
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		timer := time.NewTimer(trafficStopTimeout)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			log.Printf("traffic generator did not stop within %s", trafficStopTimeout)
		}
	}
	return c.Snapshot()
}

// Snapshot returns a concurrency-safe copy of the current generator state.
func (c *trafficController) Snapshot() models.TrafficStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.statusLocked()
}

func (c *trafficController) statusLocked() models.TrafficStatus {
	status := models.TrafficStatus{
		Running:         c.running,
		RatePerSecond:   c.ratePerSecond,
		DurationSeconds: c.durationSeconds,
		Generated:       c.generated,
		Failed:          c.failed,
		LastError:       c.lastError,
	}
	if !c.startedAt.IsZero() {
		status.StartedAt = c.startedAt.UTC().Format(time.RFC3339)
	}
	if !c.stopsAt.IsZero() {
		status.StopsAt = c.stopsAt.UTC().Format(time.RFC3339)
	}
	return status
}

func truncateTrafficError(message string) string {
	runes := []rune(message)
	if len(runes) <= maxTrafficErrorLength {
		return message
	}
	return string(runes[:maxTrafficErrorLength])
}
