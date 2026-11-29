# TraceFlow demo lab

A self-guided or classroom walkthrough of the TraceFlow tracing demo. It takes about
25–35 minutes and assumes the Compose stack is running. Every timing is approximate; the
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
| `/traces` | Checkout trace list and filters |
| `/traces/<traceId>` | Waterfall, span tree, inspector, bottleneck, Findings |
| `/compare?left=<traceId>&right=<traceId>` | Two traces side by side |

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
- **Compare**: duration, span count, service timing (earliest span per service), and each
  side's bottleneck; numeric deltas are right minus left.

An API-triggered checkout normally has **about 16 spans across 6 services**. A direct
`POST http://localhost:8080/checkout` normally has **14 spans across 5 services** because
the BFF spans are absent.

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

## Reset

Run `baseline` in the Scenario lab, or reset through the API:

```bash
curl -s -X PUT http://localhost:8090/api/demo/config \
  -H 'Content-Type: application/json' \
  -d '{"auth":{"delayMs":100,"failure":false},"payment":{"delayMs":0,"failure":false},"inventory":{"delayMs":0}}'
```

To wipe trace history as well, use `docker compose down -v` and start the stack again. See
[the README](../README.md#persistence-and-reset) and
[TROUBLESHOOTING.md](TROUBLESHOOTING.md) for details.
