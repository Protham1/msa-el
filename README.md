# TraceFlow

[![CI](https://github.com/vishruthmd/msa-el/actions/workflows/ci.yml/badge.svg)](https://github.com/vishruthmd/msa-el/actions/workflows/ci.yml)

TraceFlow is a hands-on distributed-tracing demo. One checkout request crosses **five Go
business services** and a **Go backend-for-frontend (BFF)**, and every hop is exported
with OpenTelemetry to Jaeger v2. A shorter refund flow crosses four of those services. A
React dashboard turns the traces into a waterfall, a draggable service map, deterministic
findings, and before/after comparisons.

Logs tell you what one service did. A trace tells you where one request spent its time
across all of them.

## What this demonstrates

- One trace ID shared by six independently running Go processes, plus a second refund
  trace that spans four services sequentially.
- W3C Trace Context propagation over HTTP (`traceparent`).
- Sequential work (Gateway → Auth → Order) versus concurrent work (Order → Payment and
  Inventory in parallel goroutines).
- A refund flow (API → Gateway → Order → Payment) with a `refund.settled` event.
- **Self-time** bottlenecks: span duration minus the time covered by direct children.
- **Critical path** highlighting on trace detail, derived from the spans Jaeger indexed.
- Error propagation and error origin across service boundaries.
- Fault injection with before/after comparison, without editing code.
- A bounded **live traffic generator** that records sequential checkouts until its duration
  ends or the API shuts down.
- A **command palette** (`Cmd/Ctrl+K`) for navigation and demo actions.
- A **draggable service map** with per-browser layout persistence and reset.
- The difference between trace-derived telemetry and a live reachability probe.
- Jaeger v2 persistence with Badger, plus the sampling and export limits of a demo.

## Screenshots

| Overview | Scenario lab |
| --- | --- |
| ![Overview with metrics, service health, and recent traces](docs/screenshots/overview.png) | ![Scenario lab with a baseline and fault run](docs/screenshots/scenario-lab.png) |

| Compare runs | Service map |
| --- | --- |
| ![Side-by-side trace comparison](docs/screenshots/compare.png) | ![Draggable service map with sampled metrics and a selected service](docs/screenshots/service-map.png) |

| Command palette | Mobile overview |
| --- | --- |
| ![Command palette with navigation and demo actions](docs/screenshots/command-palette.png) | ![Overview on a phone](docs/screenshots/overview-mobile.png) |

<img src="docs/screenshots/trace-detail.png" alt="Trace detail with bottleneck, findings, waterfall, inspector, and span tree" width="900" />

These captures are from the Compose stack with seeded traffic and a `slow-payment`
scenario. Run the same scenario to reproduce them.

## Architecture

```text
Browser
  │
  ▼
dashboard :5173  (nginx: static SPA + /api/* proxy)
  │
  └── /api/* ──▶ traceflow-api :8090  (BFF)
                       │
                       │ POST /checkout
                       ▼
                  gateway :8080
                    ├── POST /validate ──▶ auth-service :8081
                    └── POST /orders ────▶ order-service :8082
                                               ├── POST /charge ──▶ payment-service :8083
                                               └── POST /check ───▶ inventory-service :8084

traceflow-api ── query ──▶ Jaeger :16686
all six Go services ── OTLP/HTTP :4318 ──▶ Jaeger (Badger storage)
```

The five business services are `gateway`, `auth-service`, `order-service`,
`payment-service`, and `inventory-service`. `traceflow-api` is the sixth Go module: it is
the BFF that queries Jaeger, exposes the dashboard API, runs checkouts and refunds,
generates live traffic, and drives the simulators. The dashboard is a separate React/Vite
module. Checkout is Gateway → Auth → Order → {Payment, Inventory}; refund is
Gateway → Order → Payment and skips Auth and Inventory.

| Module | Port | Role |
| --- | --- | --- |
| `gateway` | 8080 | Checkout entry point; calls Auth, then Order |
| `auth-service` | 8081 | Simulated validation, with delay/failure controls |
| `order-service` | 8082 | Calls Payment and Inventory concurrently |
| `payment-service` | 8083 | Simulated charge, with delay/failure controls |
| `inventory-service` | 8084 | Simulated stock check, with a delay control |
| `traceflow-api` | 8090 | BFF: Jaeger queries, dashboard API, scenarios, seeding, traffic |
| `dashboard` | 5173 | React dashboard; nginx proxies `/api/*` to the BFF |

In production mode (the Compose dashboard), the browser only talks to port `5173`.
nginx serves the built SPA and proxies `/api/*` to `traceflow-api:8090`, so there is no
CORS hop. The Vite dev server calls `http://localhost:8090` directly instead.

The Go handlers bound request bodies where they read them and use HTTP server timeouts;
Order waits for both downstream calls before replying, and the services shut down
gracefully on SIGTERM.

## Quickstart

Requirements: Docker with Docker Compose v2. The first build takes a few minutes because
it compiles six Go modules and the dashboard.

```bash
docker compose up -d --build --wait
```

`--wait` returns when the health checks pass. If it fails, see
[docs/TROUBLESHOOTING.md](docs/TROUBLESHOOTING.md). Then open:

| What | URL |
| --- | --- |
| Dashboard | <http://localhost:5173> |
| Jaeger UI | <http://localhost:16686> |
| API health | <http://localhost:8090/api/health> |

On a fresh stack, Jaeger has no checkout traces yet. Seed a few healthy checkouts:

```bash
curl -s -X POST "http://localhost:8090/api/demo/seed?count=5"
```

`count` is optional (default `5`, allowed `1`–`10`). Seeding applies the baseline
configuration and leaves it active, so the dashboard's manual checkout also produces a
healthy trace. The **Generate sample traffic** button in the Scenario lab does the same
thing. You can also run a checkout from the dashboard or with:

```bash
curl -s -X POST http://localhost:8090/api/demo/checkout
```

`make up` is a shortcut for the Compose command. Stop the stack with
`docker compose down`; reset trace history with `docker compose down -v` (see
[Persistence and reset](#persistence-and-reset)).

## Five-minute demo

Follow this once the stack is healthy. The dashboard pages are listed in
[Dashboard routes](#dashboard-routes); the API equivalents use the same scenario IDs.

### 1. Baseline: one request, six services (0:00–1:00)

Seed five checkouts, open the dashboard, and open the newest trace from `/traces`.
An API-triggered checkout normally has **about 16 spans across 6 services** and takes
roughly **100 ms plus local overhead**; the Auth service's 100 ms simulated sleep usually
dominates.

Look for the nested span tree and the overlapping Payment and Inventory branches. Under
the bottleneck banner, the **Findings** panel usually calls out the concurrency saving at
`order-service`. A direct `POST http://localhost:8080/checkout` starts at Gateway instead
and normally has **14 spans across 5 services**.

### 2. Slow payment: make one branch the bottleneck (1:00–2:30)

In the **Scenario lab** on the overview, run **Slow payment** (`slow-payment`). The
scenario captures a baseline checkout, applies a 1,500 ms payment delay, captures a second
checkout, and leaves the delay active. The fault trace takes roughly **1.5 s** instead of
about 100 ms.

Open the fault trace:

- `payment.charge` is the longest span and the measured bottleneck.
- Inventory still finishes quickly, but the order step waits for Payment.
- Findings calls out the self-time bottleneck at `payment-service`; the waiting
  `order-service` parent is not blamed for the delay.

### 3. Compare the two traces (2:30–3:15)

Open **Compare** at:

```text
http://localhost:5173/compare?left=<baselineTraceId>&right=<faultTraceId>
```

The scenario response includes `baseline.traceId` and `fault.traceId`; the dashboard's
scenario result links to both and offers a **Compare baseline and fault** shortcut. The
Compare page shows side-by-side duration, span count, service timing, and each side's
bottleneck; numeric deltas are right minus left. For `slow-payment` the span/service sets
should match; the duration delta is roughly the injected 1,500 ms, and the bottleneck moves
from Auth (healthy) to Payment (slow).

### 4. Payment failure: follow the error (3:15–4:15)

Run **Payment failure** (`payment-failure`). Payment returns HTTP 500; Order, Gateway, and
the API turn that into a failed checkout.

Open the fault trace and read top-down, then bottom-up:

- `payment.charge` has error status and a recorded exception event.
- The error status propagates through `order.process`, `checkout.process`, and the
  Gateway/API spans.
- Findings reports the **error origin** at `payment-service`.
- The bottleneck banner still measures latency; it does not claim to explain the failure.

### 5. Reset and read the lab notes (4:15–5:00)

Every non-baseline scenario leaves its fault active. Run **Baseline** (`baseline`) in the
Scenario lab, or use the simulation controls to restore Auth 100 ms, Payment 0 ms,
Inventory 0 ms, and clear both failure switches. Then open a trace for any remaining
question, or continue with the longer [classroom lab](docs/DEMO.md).

## Dashboard routes

| Route | Purpose |
| --- | --- |
| `/` | Overview, service health, checkout, simulator controls, Scenario lab |
| `/services` | Draggable service map with probe status and sampled latency |
| `/traces` | Trace table, service/scenario/duration/status filters, trace-ID open |
| `/traces/:traceId` | Waterfall, span tree, inspector, bottleneck, Findings, critical path |
| `/compare?left=<traceId>&right=<traceId>` | Side-by-side trace comparison |

Press **Cmd/Ctrl+K** on any route to open the command palette: it navigates (including
Compare), runs a checkout or refund, seeds samples, runs a scenario, starts or stops live
traffic, refreshes the current route, and opens a recent trace.

The **Findings** panel is deterministic: the same trace always produces the same
findings. It can report error origin (or no error spans), the self-time bottleneck,
concurrency savings, sequential hand-off, incomplete span collection, and unaccounted
entry-point time. It shows at most five findings. **Critical path** is a separate toggle;
it highlights the chain of spans that explains the trace's wall-clock duration.

## Simulator controls

The dashboard's **Simulation** panel and the BFF API control the same in-process
simulators:

| Service | Controls | Effect |
| --- | --- | --- |
| Auth | Delay (ms), failure | Delay is applied in `auth.validate`; failure returns HTTP 401 |
| Payment | Delay (ms), failure | Delay is applied in `payment.charge`; failure returns HTTP 500 |
| Inventory | Delay (ms) | Delay is applied in `inventory.check`; always returns in stock |

The scenario presets use a 100 ms Auth delay and 1,500 ms faults. Scenario IDs are
`baseline`, `slow-payment`, `payment-failure`, `slow-inventory`, `both-slow`, `slow-auth`,
and `auth-failure`.

> **Fault scenarios leave the fault active.** They are not one-shot toggles. Run
> `baseline` or reset the controls before capturing a "clean" trace. Simulator state lives
> in each service process, so restarting a service (or the stack) restores its environment
> defaults.

Reset through the BFF with a full configuration object:

```bash
curl -s -X PUT http://localhost:8090/api/demo/config \
  -H 'Content-Type: application/json' \
  -d '{"auth":{"delayMs":100,"failure":false},"payment":{"delayMs":0,"failure":false},"inventory":{"delayMs":0}}'
```

The individual services also expose `GET`/`POST /config` (Auth on `:8081`, Payment on
`:8083`, Inventory on `:8084`) for direct experiments.

### Live traffic

The BFF can run a bounded stream of checkouts. Both body fields are optional; the defaults
are `ratePerSecond: 1` and `durationSeconds: 60`.

```bash
# Start: 2 checkouts per second for 30 seconds (202 Accepted)
curl -s -X POST http://localhost:8090/api/demo/traffic \
  -H 'Content-Type: application/json' \
  -d '{"ratePerSecond":2,"durationSeconds":30}'

# Poll status
curl -s http://localhost:8090/api/demo/traffic

Before the API is running, the Overview, Traces, and Service Map screens show explicit unavailable or waiting states rather than fabricated telemetry.

### Dashboard screens

- `/` — overview metrics, recent traces, one-click baseline/slow-payment/failure scenarios, and simulator controls
- `/services` — React Flow service topology and service detail panel
- `/traces` — searchable trace table with service and status filters
- `/traces/:traceId` — trace summary, waterfall, span hierarchy, span inspector, and measured bottleneck

### API contract used by the dashboard

| Endpoint | Purpose |
|---|---|
| `GET /api/overview` | Dashboard summary cards and recent activity |
| `GET /api/services` | Observed services |
| `GET /api/traces` | Recent trace summaries |
| `GET /api/traces/:traceID` | Trace detail and spans |
| `GET /api/dependencies` | Telemetry-derived or static demo topology |
| `POST /api/demo/checkout` | Trigger a checkout through Gateway |
| `GET /api/demo/config` | Read Payment and Inventory configuration |
| `PUT /api/demo/config` | Update Payment and Inventory configuration |

The API listens on `http://localhost:8090` by default and queries Jaeger at `http://localhost:16686`. The five business services are required for checkout and simulator controls; trace browsing requires Jaeger to have stored traces. Configure alternate addresses with:

```env
TRACEFLOW_API_PORT=8090
JAEGER_QUERY_URL=http://localhost:16686
GATEWAY_URL=http://localhost:8080
PAYMENT_SERVICE_URL=http://localhost:8083
INVENTORY_SERVICE_URL=http://localhost:8084
OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4318
```

The API uses Jaeger 2.23's stable `/api/v3/*` query endpoints and maps OTLP trace responses into dashboard-owned response DTOs. Its service, trace, and dependency routes return observed telemetry; the dependency map uses a labeled demo fallback only when no checkout traces are available. Service `status` is a TCP reachability check, not a business-success signal. Dependency nodes also report `recentRequestCount`, `recentErrorCount`, and `recentErrorRate` from checkout traces in the last five minutes, so a service can be reachable while still showing recent request errors.

Checkouts run **sequentially**, so a slow checkout lowers the effective rate; the generator
never overlaps two checkouts. Each run is labelled `demo.scenario=live` and
`demo.phase=traffic`. It stops when the duration elapses, on `DELETE`, or when the API
shuts down, and it does not survive an API restart. Polling the status creates no traces.

### Refund flow

`POST /api/demo/refund` calls Gateway `/refund`, which calls Order `/refund`, which calls
Payment `/refund`. The API-triggered trace is 10 spans across 4 services and is strictly
sequential: `refund.process` on Gateway, `order.refund` on Order, and `payment.refund` on
Payment; Payment adds a `refund.settled` event before replying.

Refunds honour the configured Payment delay with a 25 ms processing floor, but they
**ignore** the Payment failure flag. Auth and Inventory are not called, so their simulator
settings do not affect a refund. Refund traces appear in recent traces and
`GET /api/traces`; the overview's checkout latency and count metrics stay checkout-only.

## Persistence and reset

Jaeger v2 stores spans in Badger on the Compose named volume `jaeger-data`:

- `docker compose down` and `docker compose restart jaeger` **keep** trace history.
- `docker compose down -v` **deletes** the volume and all traces. The next
  `docker compose up -d --wait` recreates it.
- Retention is **30 days** (`ttl.spans: 720h` in `infra/jaeger/config.yaml`). Badger
  removes expired records during its maintenance cycle.
- `jaeger-data-init` is a one-shot container that creates the Badger directories and
  fixes their ownership before Jaeger starts.

The Compose file uses `jaegertracing/jaeger:2.23.0` with
[`infra/jaeger/config.yaml`](infra/jaeger/config.yaml). The `all-in-one` tag does not exist
for Jaeger 2.23.

Badger is single-node demo storage, not a backup or HA setup. See
[`infra/README.md`](infra/README.md) for the storage details.

## Ports

| Port | Component | Purpose |
| --- | --- | --- |
| 8080 | Gateway | Checkout entry point |
| 8081 | Auth service | Request validation and simulator |
| 8082 | Order service | Order orchestration |
| 8083 | Payment service | Payment simulator |
| 8084 | Inventory service | Inventory simulator |
| 8090 | TraceFlow API (BFF) | Dashboard API, scenarios, seeding |
| 5173 | Dashboard | nginx-served SPA and `/api/*` proxy |
| 16686 | Jaeger | UI and query API |
| 4318 | Jaeger | OTLP/HTTP receiver (spans go here) |

Jaeger's OTLP/gRPC receiver on 4317 is enabled inside the container but is not published
by Compose; this demo uses OTLP/HTTP on 4318.

## How tracing works

### Trace, span, context

A **trace** is the complete lifecycle of one request. A checkout is one trace, identified
by a globally unique trace ID. A **span** is one unit of work inside it: an operation name,
a start time and duration, a parent span ID, a status, attributes, and events.

When Gateway calls Auth, the OpenTelemetry HTTP client injects a W3C `traceparent` header:

```text
traceparent: 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01
              ──  ────────────── trace ID ──────────────  ── parent ──  flags
```

Auth extracts the trace ID and parent span ID and creates its span as a child of the
caller. Every downstream service repeats the pattern, so six processes contribute to one
connected story. This project uses the W3C Trace Context format, the same propagation
standard supported by Jaeger, Zipkin, and most observability platforms.

### Observed span tree

A manual checkout through the BFF (`POST /api/demo/checkout`) looks like this:

```text
traceflow-api  POST /api/demo/checkout          (root)
└── traceflow-api  HTTP POST                    (outbound client span)
    └── gateway  POST /checkout                 (server span)
        └── gateway  checkout.process
            ├── gateway  HTTP POST              (auth client span)
            │   └── auth-service  POST /validate
            │       └── auth-service  auth.validate        ~100 ms
            └── gateway  HTTP POST              (order client span)
                └── order-service  POST /orders
                    └── order-service  order.process
                        ├── order-service  HTTP POST  (payment, concurrent)
                        │   └── payment-service  POST /charge
                        │       └── payment-service  payment.charge
                        └── order-service  HTTP POST  (inventory, concurrent)
                            └── inventory-service  POST /check
                                └── inventory-service  inventory.check
```

A manual dashboard checkout starts with `POST /api/demo/checkout`; seeded and scenario
checkouts get their own root `demo.checkout` span instead. The rest of the tree is the
same.

Gateway calls Auth **then** Order. Order calls Payment and Inventory **concurrently**, so
the order step costs roughly `max(payment, inventory)`, not their sum. That overlap is
visible in the waterfall and is summarized by the concurrency finding.

A refund through the BFF is a shorter, strictly sequential flow:

```text
traceflow-api  POST /api/demo/refund         (root)
└── traceflow-api  HTTP POST
    └── gateway  POST /refund
        └── gateway  refund.process
            └── gateway  HTTP POST
                └── order-service  POST /refund
                    └── order-service  order.refund
                        └── order-service  HTTP POST
                            └── payment-service  POST /refund
                                └── payment-service  payment.refund  + refund.settled
```

That is 10 spans across 4 services. No Auth validation or Inventory check runs, so the
refund trace is useful for contrasting a sequential chain with the checkout fan-out.

### Self-time and Findings

Wall-clock duration alone can blame a parent for work done by its children. TraceFlow's
bottleneck uses **self-time**:

```text
self-time = span duration − union of direct-child intervals
```

Concurrent children are counted once. A span that waits 1.5 s on Payment is not the
bottleneck if its own work is negligible; `payment.charge` is. The Findings panel applies
this and a small set of deterministic heuristics to explain the trace without guessing.

### Why not just logs?

| Question | Logs | Distributed tracing |
| --- | --- | --- |
| What did one service do? | Yes | Yes |
| Which service was slow? | Correlate timestamps by hand | Waterfall and self-time |
| Concurrent or sequential? | Not visible | Overlapping spans |
| Where did an error start? | Inspect every service's logs | Error span plus parent chain |

## API

The BFF serves JSON on `http://localhost:8090` (or same-origin under
`http://localhost:5173/api/...` in the Compose dashboard).

| Method | Endpoint | Purpose |
| --- | --- | --- |
| `GET` | `/api/health` | API health; also checks Jaeger reachability |
| `GET` | `/api/overview` | Checkout metrics, p50/p95, recent demo traces |
| `GET` | `/api/services` | Canonical services with probe-backed status |
| `GET` | `/api/traces` | Demo trace summaries; `limit`, `service`, `tags`, `flow` |
| `GET` | `/api/traces/{traceID}` | Full trace detail and spans |
| `GET` | `/api/dependencies` | Service graph with sampled node latency/counts |
| `POST` | `/api/demo/checkout` | Run one checkout through Gateway |
| `POST` | `/api/demo/refund` | Run one refund through Gateway |
| `GET` | `/api/demo/config` | Read Auth, Payment, and Inventory settings |
| `PUT` | `/api/demo/config` | Apply a full simulator configuration |
| `GET` | `/api/demo/scenarios` | List scenario presets |
| `POST` | `/api/demo/scenarios/{id}/run` | Capture baseline + fault checkouts for a preset |
| `POST` | `/api/demo/seed?count=N` | Apply baseline and run 1–10 checkouts |
| `GET` | `/api/demo/traffic` | Live traffic status |
| `POST` | `/api/demo/traffic` | Start live traffic (202, 409, or 400) |
| `DELETE` | `/api/demo/traffic` | Stop live traffic; idempotent |

Notes:

- Trace search covers the previous **24 hours** and includes checkout and refund demo
  traces; health, config, and traffic-control requests are filtered before export.
  Overview duration, error, p50, and p95 metrics remain checkout-only, while recent traces
  include both flows.
- The BFF caches one shared demo snapshot for about **2 seconds**, covering checkout and
  refund traces, so the overview, service/dependency metrics, and unfiltered trace
  searches agree with each other. Overview metrics apply the checkout filter after the
  snapshot is built.
- `GET /api/traces` defaults to 20 results (maximum 1,000). `tags` is a Jaeger v3
  structured filter encoded as JSON. `flow` accepts `checkout`, `refund`, or `all`
  (default `all`); any other value returns 400.
- A successful refund returns the same result shape as a checkout (`success`,
  `gatewayStatusCode`, `traceId`, `message`). The API-triggered trace starts at
  `POST /api/demo/refund`; refunds read the Payment delay but ignore `payment.failure`.
- Live traffic accepts empty fields, uses `1`/`60` by default, and returns 202 on start,
  409 while a run is active, and 400 for invalid bounds. `generated` includes failures;
  `failed` is the subset. Starting or stopping traffic creates no trace; the generated
  checkouts do.
- Scenario runs return `baseline` and `fault` checkout results, each with a `traceId`.
  An unknown scenario ID returns 404.
- `PUT /api/demo/config` requires all fields (`auth.delayMs`, `auth.failure`,
  `payment.delayMs`, `payment.failure`, `inventory.delayMs`). The dashboard sends the full
  object.
- The API maps Jaeger's stable `/api/v3/*` query responses into dashboard-owned DTOs.

Example: run a scenario and keep the returned trace IDs for Compare.

```bash
curl -s -X POST http://localhost:8090/api/demo/scenarios/slow-payment/run
```

## Configuration

Host-run defaults for the API and Auth simulator are in [`.env.example`](.env.example);
Payment and Inventory default to `0` in code. Compose sets its own container-internal URLs
in `docker-compose.yml`.

| Variable | Default | Used by | Notes |
| --- | --- | --- | --- |
| `TRACEFLOW_API_PORT` | `8090` | API | HTTP listen port |
| `JAEGER_QUERY_URL` | `http://localhost:16686` | API | Jaeger query base URL |
| `GATEWAY_URL` | `http://localhost:8080` | API | Checkout target |
| `AUTH_SERVICE_URL` | `http://localhost:8081` | Gateway, API | Validation and probe target |
| `ORDER_SERVICE_URL` | `http://localhost:8082` | Gateway, API | Order target and probe |
| `PAYMENT_SERVICE_URL` | `http://localhost:8083` | Order, API | Charge target and probe |
| `INVENTORY_SERVICE_URL` | `http://localhost:8084` | Order, API | Check target and probe |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `localhost:4318` | All Go services | OTLP/HTTP receiver |
| `AUTH_DELAY_MS` | `100` | Auth | Initial delay; runtime control overrides |
| `AUTH_FAILURE` | `false` | Auth | Initial failure state |
| `PAYMENT_DELAY_MS` | `0` | Payment | Initial delay |
| `PAYMENT_FAILURE` | `false` | Payment | Initial failure state |
| `INVENTORY_DELAY_MS` | `0` | Inventory | Initial delay |
| `CORS_ALLOWED_ORIGINS` | `http://localhost:5173,http://127.0.0.1:5173` | API | Comma-separated browser origins |
| `VITE_API_BASE_URL` | unset | Dashboard | Dev-only API override; production uses same-origin `/api` |

> **OTLP endpoint gotcha:** the five business services expect `host:port` (for example
> `jaeger:4318` in Compose or `localhost:4318` on the host). Only `traceflow-api` also
> accepts a full URL such as `http://jaeger:4318`. Do not append `/v1/traces`; the
> exporter adds the path.

Business-service simulator environment variables are initial values. The simulator
endpoints change the live values without restarting anything.

## Testing and CI

```bash
make check     # go vet, go test, go build for all six Go modules + npm test/build for the dashboard
make test      # go test for all six Go modules + npm test/build for the dashboard
make fmt       # gofmt all service Go files
cd dashboard && npm test   # Vitest unit tests
docker compose config --quiet
```

`make check` needs dashboard dependencies once: `cd dashboard && npm ci`. The Makefile
targets are optional; each command can be run directly from its module directory.

| Command | What it does |
| --- | --- |
| `make up` | `docker compose up -d --build --wait` |
| `make down` | `docker compose down` |
| `make logs` | Follow logs from the stack |
| `make check` | Vet, test, and build every Go module, then test and build the dashboard |
| `make test` | Go tests for every module, then test and build the dashboard |
| `make fmt` | Format service Go files |
| `make clean` | Remove generated binaries, `dashboard/dist`, and build info |

CI (`.github/workflows/ci.yml`) runs a Go matrix over all six modules (`go vet`, `go test`,
`go build`), the dashboard job (`npm ci`, `npm test`, `npm run build`), and
`docker compose config --quiet` on every push and pull request. Go handler tests cover the
live traffic bounds and lifecycle (including duplicate start, stop, and API close) and the
refund path; running `go test -race ./...` in `services/traceflow-api` also exercises the
generator's shared state. Vitest covers the critical-path and span-search helpers. Exact
test counts are not listed here because they change. See
[CONTRIBUTING.md](CONTRIBUTING.md) for repository conventions and the scenario/compare
workflow.

## Local development

Requirements:

- Go 1.27.1 or newer (each module's `go.mod` pins the version)
- Node.js 20 or newer with npm
- Docker with Docker Compose v2 (for Jaeger, or for the full stack)

Clone and enter the repository:

```bash
git clone https://github.com/vishruthmd/msa-el.git
cd msa-el
```

For the one-command path, use the [Quickstart](#quickstart). To run the Go services and
the dashboard on the host with live reload, stop any running Compose stack first
(`docker compose down`) so the host processes can bind the demo ports, then start Jaeger:

```bash
docker compose up -d jaeger
```

This publishes Jaeger on `16686` and `4318` and keeps the Badger volume. Then start each
Go module from its own directory, in its own terminal (order does not matter; they listen
independently):

```bash
# terminal 1
cd services/auth-service && go run .

# terminal 2
cd services/gateway && go run .

# terminal 3
cd services/order-service && go run .

# terminal 4
cd services/payment-service && go run .

# terminal 5
cd services/inventory-service && go run .

# terminal 6
cd services/traceflow-api && go run .
```

The host defaults match Compose's published ports: Jaeger at `localhost:16686`, services
at `localhost:8080`–`8084`, API at `localhost:8090`, OTLP at `localhost:4318`.

Start the dashboard in a seventh terminal:

```bash
cd dashboard
npm ci
npm run dev
```

Open <http://localhost:5173>. The Vite dev server calls `http://localhost:8090` directly;
the CORS defaults allow the Vite origin. Set `VITE_API_BASE_URL` only if the API lives
elsewhere, and restart the dev server after changing it.

Verify a host-run setup:

```bash
curl -s http://localhost:8080/health
curl -s http://localhost:8081/health
curl -s http://localhost:8082/health
curl -s http://localhost:8083/health
curl -s http://localhost:8084/health
curl -s http://localhost:8090/api/health
curl -s -X POST "http://localhost:8090/api/demo/seed?count=3"
```

**PowerShell note:** the same commands work in PowerShell; use `curl.exe` (the `curl`
alias is `Invoke-WebRequest`), and replace `cd ... && ...` with
`Push-Location services/<module>; go run .; Pop-Location` if you prefer. `npm ci` and
`npm run dev` are unchanged. `make` is optional and not required on Windows.

Stop host-run terminals with `Ctrl+C`. Stop the Jaeger container with
`docker compose stop jaeger` (or `docker compose down` to remove the stack containers).

## Limitations

TraceFlow is a **local teaching demo**, not a production service.

- No authentication, authorization, TLS, or multi-tenancy. Do not expose the ports to an
  untrusted network.
- All demo ports are published on the host. The dashboard, API, Jaeger UI, and all five
  business services are directly reachable.
- Auth, Payment, and Inventory are simulators. No real payment, stock, or identity system
  is involved.
- Overview metrics and service latency/counts are **sampled**. The API scans at most the
  newest 1,000 traces in the 24-hour window, then keeps checkout and refund demo traces.
  When that upstream page is full, `metricsPartial` is `true` and `totalTraces` is `null`.
  `sampleCount`, `totalTraces`, and the overview percentiles describe the checkout traces
  actually used; refunds are excluded from those metrics but included in recent traces
  and sampled service/dependency counts.
- Service status is a **TCP reachability probe** (750 ms timeout, 5 s cache), not an HTTP
  health check. It deliberately creates no spans. A service can be TCP-reachable while
  its application-level behavior is degraded.
- Spans are exported in batches (1 s batch timeout per service). A just-finished trace can
  be incomplete for a few seconds; `/api/traces` may lag and the dashboard refetches recent
  traces. "Not indexed yet" is normal, not proof of data loss.
- Trace search covers only the previous 24 hours and only checkout and refund demo traces.
  Health, config, and traffic-control requests are filtered out to keep the teaching data
  clean.
- The Findings completeness heuristic recognizes the healthy checkout shape (about
  16 spans / 6 services), a direct gateway checkout (14/5), an API-triggered refund
  (10/4), and a direct gateway refund (8/3). A failure that short-circuits before the
  fan-out can still legitimately look "incomplete"; for failures the missing downstream
  services are the signal.
- Refunds ignore the Payment failure flag and apply a 25 ms processing floor to the
  configured Payment delay. A payment-failure scenario breaks checkouts, not refunds.
- Live traffic is a bounded local demo generator (0.2–5 checkouts/s, 10–900 s), not a load
  test. Checkouts run sequentially, so the effective rate drops when a checkout is slow.
  It stops with the API and does not resume after a restart.
- The service map layout is stored in browser `localStorage`, separately for the desktop
  and compact layouts. Another browser, a different profile, or cleared site data starts
  from the default arrangement.
- Simulator state is in-process. Restarting a service resets it to environment defaults;
  scenario runs intentionally leave their fault active.
- Jaeger uses single-node Badger storage with a 30-day TTL. There is no backup, replication,
  or HA story. `docker compose down -v` permanently deletes trace history.
- The comparison view is a client-side read of two trace-detail responses; it compares what
  Jaeger has indexed, not a statistically controlled experiment.

## License

MIT. See [LICENSE](LICENSE).
