package handlers

import (
	"fmt"
	"log"
	"net/http"
	"strconv"

	"traceflow/traceflow-api/models"
)

const (
	defaultSeedRuns = 5
	minSeedRuns     = 1
	maxSeedRuns     = 10
)

// baselineDemoConfig is the healthy checkout configuration every scenario
// starts from. Presets only change the service that teaches the fault.
func baselineDemoConfig() models.DemoConfig {
	return models.DemoConfig{
		Auth:      models.AuthConfig{DelayMs: 100},
		Payment:   models.PaymentConfig{},
		Inventory: models.InventoryConfig{},
	}
}

var scenarioPresets = []models.Scenario{
	{
		ID:          "baseline",
		Name:        "Baseline",
		Description: "Healthy checkout: auth validates in 100 ms while payment and inventory respond immediately.",
		Config:      baselineDemoConfig(),
	},
	{
		ID:          "slow-payment",
		Name:        "Slow payment",
		Description: "Payment adds 1500 ms, so the checkout succeeds but the payment span dominates.",
		Config: models.DemoConfig{
			Auth:    models.AuthConfig{DelayMs: 100},
			Payment: models.PaymentConfig{DelayMs: 1500},
		},
	},
	{
		ID:          "payment-failure",
		Name:        "Payment failure",
		Description: "Payment returns HTTP 500; the order and gateway propagate the failure.",
		Config: models.DemoConfig{
			Auth:    models.AuthConfig{DelayMs: 100},
			Payment: models.PaymentConfig{Failure: true},
		},
	},
	{
		ID:          "slow-inventory",
		Name:        "Slow inventory",
		Description: "Inventory adds 1500 ms, stretching the order step while payment stays fast.",
		Config: models.DemoConfig{
			Auth:      models.AuthConfig{DelayMs: 100},
			Inventory: models.InventoryConfig{DelayMs: 1500},
		},
	},
	{
		ID:          "both-slow",
		Name:        "Payment and inventory slow",
		Description: "Payment and inventory each add 1500 ms, so their latencies stack in one checkout.",
		Config: models.DemoConfig{
			Auth:      models.AuthConfig{DelayMs: 100},
			Payment:   models.PaymentConfig{DelayMs: 1500},
			Inventory: models.InventoryConfig{DelayMs: 1500},
		},
	},
	{
		ID:          "slow-auth",
		Name:        "Slow auth",
		Description: "Auth takes 1500 ms, delaying every later step in the checkout.",
		Config: models.DemoConfig{
			Auth: models.AuthConfig{DelayMs: 1500},
		},
	},
	{
		ID:          "auth-failure",
		Name:        "Auth failure",
		Description: "Auth returns HTTP 401 after 100 ms, so order and payment are never called.",
		Config: models.DemoConfig{
			Auth: models.AuthConfig{DelayMs: 100, Failure: true},
		},
	},
}

func scenarioByID(id string) (models.Scenario, bool) {
	for _, scenario := range scenarioPresets {
		if scenario.ID == id {
			return scenario, true
		}
	}
	return models.Scenario{}, false
}

func (a *API) scenarios(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, scenarioPresets)
}

// runScenario captures a baseline checkout, applies the requested fault, and
// captures a second checkout. The fault configuration stays active so the
// dashboard's manual checkout continues to show the fault.
func (a *API) runScenario(w http.ResponseWriter, r *http.Request) {
	scenario, exists := scenarioByID(r.PathValue("scenarioID"))
	if !exists {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "scenario not found"})
		return
	}

	previous, err := a.readDemoConfig(r.Context())
	if err != nil {
		log.Printf("scenario %s: read current config: %v", scenario.ID, err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}

	baseline := baselineDemoConfig()
	if err := a.applyDemoConfig(r.Context(), baseline, previous); err != nil {
		log.Printf("scenario %s: apply baseline config: %v", scenario.ID, err)
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": fmt.Sprintf("could not apply baseline configuration: %v", err),
		})
		return
	}

	baselineResult, err := a.performCheckout(r.Context(), scenario.ID, "baseline")
	if err != nil {
		log.Printf("scenario %s: baseline checkout: %v", scenario.ID, err)
		writeScenarioCheckoutError(w, "baseline", baselineResult)
		return
	}

	if scenario.Config != baseline {
		if err := a.applyDemoConfig(r.Context(), scenario.Config, baseline); err != nil {
			log.Printf("scenario %s: apply fault config: %v", scenario.ID, err)
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"error": fmt.Sprintf("could not apply %s configuration: %v", scenario.ID, err),
			})
			return
		}
	}

	faultResult, err := a.performCheckout(r.Context(), scenario.ID, "fault")
	if err != nil {
		log.Printf("scenario %s: fault checkout: %v", scenario.ID, err)
		writeScenarioCheckoutError(w, "fault", faultResult)
		return
	}

	writeJSON(w, http.StatusOK, models.ScenarioRun{
		Scenario: scenario,
		Baseline: baselineResult,
		Fault:    faultResult,
	})
}

func writeScenarioCheckoutError(w http.ResponseWriter, phase string, result models.CheckoutResult) {
	message := result.Error
	if message == "" {
		message = "checkout failed"
	}
	writeJSON(w, http.StatusBadGateway, map[string]string{
		"error": fmt.Sprintf("%s checkout failed: %s", phase, message),
	})
}

// seed applies the baseline configuration and runs independent checkouts so a
// fresh Jaeger has comparable traces to explore.
func (a *API) seed(w http.ResponseWriter, r *http.Request) {
	count := defaultSeedRuns
	if raw := r.URL.Query().Get("count"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < minSeedRuns || parsed > maxSeedRuns {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("count must be between %d and %d", minSeedRuns, maxSeedRuns),
			})
			return
		}
		count = parsed
	}

	previous, err := a.readDemoConfig(r.Context())
	if err != nil {
		log.Printf("seed: read current config: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if err := a.applyDemoConfig(r.Context(), baselineDemoConfig(), previous); err != nil {
		log.Printf("seed: apply baseline config: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": fmt.Sprintf("could not apply baseline configuration: %v", err),
		})
		return
	}

	result := models.SeedResult{
		TraceIDs: make([]string, 0, count),
		Runs:     make([]models.CheckoutResult, 0, count),
	}
	for i := 0; i < count; i++ {
		run, err := a.performCheckout(r.Context(), "seed", "warmup")
		if err != nil {
			log.Printf("seed: checkout %d of %d: %v", i+1, count, err)
			writeScenarioCheckoutError(w, "seed", run)
			return
		}
		result.TraceIDs = append(result.TraceIDs, run.TraceID)
		result.Runs = append(result.Runs, run)
	}
	writeJSON(w, http.StatusOK, result)
}
