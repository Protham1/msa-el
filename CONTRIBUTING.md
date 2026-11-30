# Contributing to TraceFlow

TraceFlow is a distributed-tracing teaching demo. A checkout request flows through five
Go business services and a Go backend-for-frontend (BFF), with OpenTelemetry spans exported
to Jaeger and a React dashboard on top. It is not a production service: there is no real
authentication, payment, inventory, or hardening story. Keep changes focused on making the
tracing lesson clearer and more reliable.

## Prerequisites

- Go 1.27.1 or newer (pinned by each module's `go.mod`)
- Node.js 20 or newer with npm
- Docker with Docker Compose v2

## Local setup

The fastest path starts the full stack, including Jaeger and the dashboard:

```bash
make up        # docker compose up -d --build --wait
make logs      # follow logs from all services
make down      # stop the stack
```

The dashboard is at <http://localhost:5173>, Jaeger at <http://localhost:16686>, and the
API at <http://localhost:8090>. See the [README](README.md) for the demo walkthrough and
[docs/DEMO.md](docs/DEMO.md) for the lab exercises.

For host-based development, each Go module runs independently from its own directory
(for example, `cd services/gateway && go run .`). Start Jaeger first with
`docker compose up -d jaeger`, then run the dashboard:

```bash
cd dashboard
npm ci
npm run dev
```

The Vite dev server calls the API at `http://localhost:8090` directly. The Compose
dashboard uses same-origin `/api` through nginx.

## Repository layout

There are six independent Go modules under `services/`, plus the dashboard:

| Module | Role |
| --- | --- |
| `gateway` | Checkout entry point; calls auth, then order |
| `auth-service` | Simulated request validation, with delay/failure controls |
| `order-service` | Orchestrates payment and inventory concurrently |
| `payment-service` | Simulated payment processing, with delay/failure controls |
| `inventory-service` | Simulated inventory check, with a delay control |
| `traceflow-api` | BFF that queries Jaeger, runs scenarios, and drives the dashboard |
| `dashboard` | React/Vite UI |

Because they are separate modules, run `go` commands from the module directory, or use the
Makefile targets that visit all six.

## Checks

Run the same checks as CI before opening a pull request:

```bash
make check                  # go vet, go test, go build for all modules + npm test/build for the dashboard
make test                   # go test for all modules + npm test/build for the dashboard
cd dashboard && npm test    # Vitest unit tests
make fmt                    # gofmt -w on service Go files
docker compose config --quiet
```

`make check` requires dashboard dependencies. Run `npm ci` in `dashboard/` first if they
are missing. Do not start a second Compose stack just to validate configuration if ports
are already in use.

CI (`.github/workflows/ci.yml`) runs a Go matrix over all six modules, the dashboard job
(`npm ci`, `npm test`, `npm run build`), and `docker compose config --quiet` on every push
and pull request.

## Scenario and compare conventions

Scenario presets live in `services/traceflow-api/handlers/scenarios.go`; the UI and API
both consume them, so keep one source of truth.

- Use a stable kebab-case ID (`slow-payment`, `auth-failure`) and a short human name and
  description. IDs are API paths and appear in the UI.
- Start every preset from `baselineDemoConfig()` (Auth 100 ms, no failures). Change only
  the service that teaches the fault; avoid stacking unrelated faults unless the scenario
  is intentionally `both-slow`.
- Keep the demo vocabulary consistent: 100 ms for the healthy Auth delay and 1,500 ms for
  a slow fault. The BFF's `PUT /api/demo/config` validates the demo preset delays; direct
  service `/config` calls are more permissive.
- `runScenario` captures a baseline checkout, applies the preset, captures a fault
  checkout, and **leaves the fault active**. Do not silently reset it afterward; that is
  what the `baseline` preset and the simulator controls are for.
- Scenario and seed checkouts get their own root `demo.checkout` span tagged with
  `demo.scenario` and `demo.phase`. Keep `isCheckoutTrace` in `handlers/api.go` matching the
  root operation so scenario and seed traces remain visible in the dashboard.
- Compare links use two trace IDs: `/compare?left=<baselineTraceId>&right=<faultTraceId>`.
  Trace IDs are 16 or 32 hexadecimal characters. Keep comparison logic client-side over
  the existing trace-detail response unless a new API contract is genuinely needed.
- Findings are deterministic heuristics over span timing and parentage. Add or update a
  Vitest test in `dashboard/src/lib/` when changing them, and keep span-count expectations
  honest: about 16 spans / 6 services for an API-triggered checkout, about 14 / 5 for a
  direct gateway checkout, and fewer when a failure short-circuits the flow.

## Scope and style

- Demo-only changes: no real payment, auth, or inventory integrations; no production
  deployment or hardening work.
- Keep the fixed demo ports and the dashboard/API same-origin setup unless the change is
  explicitly about topology.
- Do not commit generated output such as `dashboard/dist`, `node_modules`, local binaries,
  or `.env` files. Do not commit secrets.
- Use short, imperative commit subjects, preferably Conventional Commits:
  ```text
  feat(dashboard): add service health panel
  fix(tracing): preserve parent span on retries
  chore(ci): cache Go modules
  ```
- Explain the why in the body when it is not obvious. Update the [README](README.md) or
  [docs/DEMO.md](docs/DEMO.md) when a user-visible workflow changes.
