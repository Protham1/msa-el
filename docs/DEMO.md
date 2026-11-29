# TraceFlow demo lab

A self-guided or classroom walkthrough of the TraceFlow tracing demo. It takes about
35–45 minutes and assumes the Compose stack is running. Every timing is approximate; the
local stack adds a little overhead. No screenshots are included yet — run the stack and
follow along.

## Before you start

```bash
docker compose up -d --build --wait
curl -s -X POST "http://localhost:8090/api/demo/seed?count=5"
```

The seed call applies the healthy baseline and creates five checkout traces, so a fresh
Jaeger has something to show. The Scenario lab's **Generate sample traffic** button does
the same thing. Open the dashboard at <http://localhost:5173>.

### UI routes

| Route | What it shows |
| --- | --- |
| `/` | Overview, checkout, simulator controls, Scenario lab |
| `/services` | Draggable service map, probe status, sampled latency |
| `/traces` | Checkout and refund trace list, service/scenario/duration/status filters, trace-ID open |
| `/traces/<traceId>` | Waterfall, span tree, inspector, bottleneck, Findings, critical path |
| `/compare?left=<traceId>&right=<traceId>` | Two traces side by side |

Press **Cmd/Ctrl+K** on any route for the command palette: navigate, run a checkout or
refund, seed samples, run a scenario, start or stop live traffic, refresh, or open a recent
trace. Arrow keys move the selection, Enter runs it, and Escape closes the palette.

### Scenario IDs

| ID | What it changes |
| --- | --- |
| `baseline` | Healthy: Auth 100 ms, no failures |
| `slow-payment` | Payment +1,500 ms |
| `payment-failure` | Payment returns HTTP 500 |
| `slow-inventory` | Inventory +1,500 ms |
| `both-slow` | Payment and Inventory each +1,500 ms |
| `slow-auth` | Auth +1,500 ms |
| `auth-failure` | Auth returns HTTP 401 after 100 ms |

Run a scenario from the **Scenario lab** on the overview, or with the API:

```bash
curl -s -X POST http://localhost:8090/api/demo/scenarios/slow-payment/run
```

Each run first captures a **baseline** checkout, then applies the scenario and captures a
**fault** checkout. The response contains `baseline.traceId` and `fault.traceId`. A
non-baseline scenario leaves its fault active; running `baseline` resets the simulators.

### How to read a trace

- **Waterfall**: horizontal bars show when each span started and how long it took.
  Overlap is concurrency; a bar that starts after another ends is a hand-off.
- **Span tree**: the parent/child structure. Indentation is the call path.
- **Bottleneck banner**: the span with the largest self-time (duration minus direct-child
  time), not simply the longest wall-clock span.
- **Findings**: deterministic explanations of error origin, bottleneck, concurrency,
  sequential hand-off, incomplete collection, and entry-point self-time.
- **Critical path**: a toggle that highlights the chain of spans explaining the trace's
  wall-clock duration.
- **Compare**: duration, span count, service timing (earliest span per service), and each
  side's bottleneck; numeric deltas are right minus left.

An API-triggered checkout normally has **about 16 spans across 6 services**. A direct
`POST http://localhost:8080/checkout` normally has **14 spans across 5 services** because
the BFF spans are absent. An API-triggered refund has **10 spans across 4 services**; a
direct `POST http://localhost:8080/refund` has **8 spans across 3 services**. Findings
recognizes all four shapes, so a complete refund is not reported as still collecting.

## Exercises

### 1. Follow one request across six services

**Setup:** run `baseline` (or use a seeded trace), open `/traces`, and select the newest
trace.

**Observe:** the trace starts at `traceflow-api` — seeded and scenario checkouts use the
root operation `demo.checkout`, while a checkout triggered from the dashboard's **Run
checkout** button uses `POST /api/demo/checkout`. From there it enters `gateway`, validates
with `auth-service`, then calls `order-service`. Under `order.process`, Payment and
Inventory appear as sibling branches. The healthy trace takes roughly 100 ms plus
overhead, and Auth's 100 ms sleep usually dominates.

**Answer:** one trace connects the BFF, Gateway, Auth, Order, Payment, and Inventory; the
16 spans are the server/client spans for each hop plus the manual `checkout.process`,
`order.process`, `auth.validate`, `payment.charge`, and `inventory.check` spans.

### 2. Separate concurrency from sequential hand-off

**Setup:** run `slow-auth`, open the fault trace, and compare it with the baseline trace
from the same run.

**Observe:** `auth.validate` takes roughly 1.5 s. The Order call starts only after Auth
finishes, so the whole checkout shifts later by about the same amount. Payment and
Inventory still overlap each other, though their overlap may be too small for Findings to
call out. Findings reports a **sequential hand-off** at `gateway`.

**Answer:** Auth is sequential and on the critical path; Payment and Inventory are
concurrent, so their work is bounded by the slower branch rather than their sum.

### 3. Find the bottleneck by self-time

**Setup:** run `slow-payment`, open the fault trace, and read the bottleneck banner and
Findings.

**Observe:** `payment.charge` takes roughly 1.5 s and the trace takes roughly 1.6 s.
`order.process` is long too, but most of its time is covered by its Payment child, so its
self-time is small. Findings names `payment-service` as the bottleneck; it does not blame
the waiting Order parent. In a baseline trace, the same rule usually names Auth's 100 ms
sleep.

**Answer:** self-time attributes the delay to the span doing the work, not to the parent
that waits for it.

### 4. Slow inventory versus slow payment

**Setup:** run `slow-inventory`, open its fault trace, then run `slow-payment` and open
that fault trace. Compare each with its baseline.

**Observe:** both faults add roughly 1.5 s to the checkout, but the long span is
`inventory.check` in one trace and `payment.charge` in the other. The service sets and
span counts are otherwise the same. Findings moves the bottleneck to the service that owns
the delay. If you run `both-slow`, both branches take about 1.5 s and the checkout still
takes roughly 1.6 s, not 3.1 s.

**Answer:** the checkout waits for `max(payment, inventory)`, not the sum; the bottleneck
identifies which branch is responsible.

### 5. Watch an error propagate

**Setup:** run `payment-failure`, open the fault trace, and compare it with the baseline.

**Observe:** `payment.charge` has error status and an exception event. The error status is
visible on the Order, Gateway, and API spans that depend on it, and the checkout response
is a failure. Findings reports the **error origin** at `payment-service`. The span count
and service set can still match the baseline because all hops ran; the statuses differ.

**Answer:** the failure starts at the deepest errored leaf (`payment.charge`) and
propagates outward; the trace pinpoints the origin instead of leaving you to grep logs.

### 6. Stop at authentication

**Setup:** run `auth-failure`, open the fault trace, and compare it with the baseline.

**Observe:** `auth.validate` has error status; Auth returns HTTP 401 and Gateway returns
401. Order, Payment, and Inventory are never called, so those spans and services are
absent. Findings still reports the error origin at `auth-service`. A shorter trace is the
expected result here, not missing data. The completeness heuristic assumes a full checkout
shape, so it may also say **Still collecting spans**; the missing downstream services are
the reliable signal.

**Answer:** a failure before the fan-out short-circuits the checkout; the missing
downstream spans are the lesson, not a collection bug.

### 7. Catch a partial trace and a sampled metric

**Setup:** run `seed` with a larger count, then immediately open the newest trace:

```bash
curl -s -X POST "http://localhost:8090/api/demo/seed?count=10"
```

**Observe:** the trace detail can show a **Collecting spans…** badge and fewer than the
usual 16 spans, and Findings can say **Still collecting spans**. Each service exports its
own OTLP batch; wait a few seconds and the page refetches quietly. This is different from
the overview's sampling: the API scans at most the newest 1,000 traces in the 24-hour
window. If that scan is full, the dashboard shows a **Partial sample** caption; check
`GET /api/overview` for `sampleCount`, `metricsPartial`, and a `null` `totalTraces`.

**Answer:** a live trace can be temporarily incomplete because exports are batched, while
overview metrics are a sample of at most 1,000 scanned traces — neither is a statement
that the trace backend lost data permanently.

### 8. Optional challenge: explain "both slow" with Compare

**Setup:** run `both-slow`, then open:

```text
http://localhost:5173/compare?left=<slow-payment-fault-traceId>&right=<both-slow-fault-traceId>
```

**Observe:** the two traces have similar total durations even though `both-slow` delays
two services. Both branches overlap, so the second delay is mostly hidden. The bottleneck
may land on either branch depending on small timing differences; Findings still reports a
concurrency saving at `order-service`.

**Answer:** Compare shows why adding work to a parallel branch does not necessarily add
the same amount to end-to-end latency; you must inspect the critical path.

### 9. Generate live traffic and inspect a live trace

**Setup:** with the stack healthy, start a 30-second run at 2 checkouts per second:

```bash
curl -s -X POST http://localhost:8090/api/demo/traffic \
  -H 'Content-Type: application/json' \
  -d '{"ratePerSecond":2,"durationSeconds":30}'
```

**Observe:** the response is 202 with `running: true`, `startedAt`, and `stopsAt`. The
overview's recent traces and the `/traces` list fill as spans are indexed. Each generated
trace is labelled `demo.scenario=live` and `demo.phase=traffic`. The status endpoint
returns `generated` and `failed`; `lastError` appears only after a failed checkout. Stop
early with:

```bash
curl -s -X DELETE http://localhost:8090/api/demo/traffic
```

The delete is idempotent, and a second start while the run is active returns 409. Polling
`GET /api/demo/traffic` creates no traces. Because checkouts run sequentially, a slow
simulator setting can make `generated` lower than rate × duration.

**Answer:** live traffic exercises the same checkout path repeatedly without a client loop;
the generator is bounded, sequential, and stops at its duration or when the API shuts down.

### 10. Compare a refund with a checkout

**Setup:** run a refund from the command palette or with:

```bash
curl -s -X POST http://localhost:8090/api/demo/refund
```

Open the newest refund trace from `/traces` (the response includes `traceId`).

**Observe:** the API-triggered refund has **10 spans across 4 services**: `traceflow-api`
(root and outbound client), `gateway` (server, `refund.process`, outbound client),
`order-service` (server, `order.refund`, outbound client), and `payment-service` (server,
`payment.refund`). `payment.refund` carries a `refund.settled` event. There is no Auth or
Inventory branch. Run a checkout and compare:

```text
http://localhost:5173/compare?left=<refundTraceId>&right=<checkoutTraceId>
```

The checkout has about 16 spans / 6 services and a concurrent Payment/Inventory fan-out;
the refund is strictly sequential. Different service sets are expected, not incomplete
collection. Refunds use Payment's delay (minimum 25 ms) but ignore `payment.failure`; the
overview's checkout latency and count metrics exclude refunds, while recent traces include
them.

**Answer:** the same tracing machinery covers a second flow with a different shape; refunds
are demo traces, not part of the checkout metrics.

### 11. Arrange the service map

**Setup:** open `/services`.

**Observe:** drag a node. A **Custom layout** flag appears and the position is saved in the
browser. Reload the page; the arrangement persists. Select a node and use the arrow keys to
nudge it 20 px; hold Shift for 60 px. Selecting a node also emphasizes its connected edges
and dims unrelated nodes. The minimap and zoom controls stay available at wide viewport
sizes; **Reset layout** removes the saved arrangement and restores the default.

**Answer:** the layout is presentation state stored per browser and per compact/desktop
layout; probe status and sampled latency still come from the API, not from the arrangement.

### 12. Drive the demo from the command palette

**Setup:** press Cmd/Ctrl+K anywhere in the dashboard.

**Observe:** type `refund` and press Enter; the palette reports the result and links to the
trace. Open the palette again and type `traffic` to start or stop live traffic, or
`compare` to navigate. Recent traces are listed by root operation and time. Escape closes
the palette and returns focus to where it was.

**Answer:** the palette is a keyboard-first wrapper over the existing API calls; it does
not add a separate control plane or bypass the simulator state.

## Reset

Run `baseline` in the Scenario lab, or reset through the API:

```bash
curl -s -X PUT http://localhost:8090/api/demo/config \
  -H 'Content-Type: application/json' \
  -d '{"auth":{"delayMs":100,"failure":false},"payment":{"delayMs":0,"failure":false},"inventory":{"delayMs":0}}'
```

Live traffic is independent of the simulator configuration. Stop it with
`DELETE /api/demo/traffic` before a reset if you want a clean cutoff; restarting the API
also stops it. Refunds still work while `payment.failure` is on, because refunds ignore
that flag.

To wipe trace history as well, use `docker compose down -v` and start the stack again. See
[the README](../README.md#persistence-and-reset) and
[TROUBLESHOOTING.md](TROUBLESHOOTING.md) for details.
