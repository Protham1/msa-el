# Contributing to TraceFlow

TraceFlow is a distributed-tracing demo: a checkout request flows through five
Go services, a Go backend-for-frontend (BFF), OpenTelemetry, Jaeger, and a
React dashboard. It is a teaching and demo project, not a production service.
There is no persistence, authentication, or hardening story here; keep changes
focused on making the tracing demo clearer and more reliable.

## Prerequisites

- Go 1.27 or newer
- Node.js 20 or newer with npm
- Docker with Docker Compose

## Local setup

The fastest path starts the full stack, including Jaeger and the dashboard:

```bash
make up        # docker compose up -d --build --wait
make logs      # follow logs from all services
make down      # stop the stack
```

The dashboard is served at <http://localhost:5173>, Jaeger at
<http://localhost:16686>, and the API at <http://localhost:8090>.

For host-based development, each Go module runs independently from its own
directory (for example, `cd services/gateway && go run .`). Start Jaeger on
ports 4318 and 16686 first. For the dashboard:

```bash
cd dashboard
npm ci
npm run dev
```

## Repository layout

There are six independent Go modules under `services/`:

| Module | Role |
| --- | --- |
| `gateway` | Checkout entry point; calls auth, then order |
| `auth-service` | Simulated request validation |
| `order-service` | Orchestrates payment and inventory concurrently |
| `payment-service` | Simulated payment processing, with delay/failure controls |
| `inventory-service` | Simulated inventory check, with a delay control |
| `traceflow-api` | BFF that queries Jaeger and drives the dashboard |

Because they are separate modules, run `go` commands from the module
directory, or use the Makefile targets that visit all six.

## Checks

Run the same checks as CI before opening a pull request:

```bash
make check     # go vet, go test, go build for all modules + dashboard build
make test      # go test for all modules + dashboard build
make fmt       # gofmt -w on service Go files
```

`make check` requires dashboard dependencies (`npm ci` in `dashboard/` if they
are missing). CI also runs `docker compose config --quiet`; you can run that
directly after changing the Compose file. Do not start a second Compose stack
just to validate configuration if ports are already in use.

## Commit style

Use short, imperative subjects, preferably in Conventional Commit form:

```text
feat(dashboard): add service health panel
fix(tracing): preserve parent span on retries
chore(ci): cache Go modules
```

Keep commits focused and explain the why in the body when it is not obvious.
Do not commit generated output such as `dashboard/dist`, `node_modules`, or
local binaries. Do not commit secrets or local `.env` files.
