# Troubleshooting

Start with the three quick checks:

```bash
docker compose ps
docker compose logs --tail=200 traceflow-api
curl -s http://localhost:8090/api/health
```

Then find the symptom below.

## The stack never becomes healthy

`docker compose up -d --build --wait` exits non-zero when a health check fails.

1. See which container is not `healthy` or exited:
   ```bash
   docker compose ps --all
   ```
2. Read its logs:
   ```bash
   docker compose logs --tail=200 jaeger
   docker compose logs --tail=200 traceflow-api
   docker compose logs --tail=200 gateway
   ```
3. Check that `jaeger-data-init` exited with status 0. It is a one-shot container that
   prepares the Badger volume; if it failed, Jaeger cannot start.
4. Check for a port conflict (next section). A container that cannot bind its published
   port will keep restarting or fail its health check.
5. If the failure is a build error, rebuild the affected image and read the first error,
   not just the last line:
   ```bash
   docker compose build traceflow-api
   ```

The API's `/api/health` returns 503 when Jaeger is unreachable, so an "unhealthy" API is
often a Jaeger problem. The dashboard starts only after the API is healthy, but its nginx
health check does not keep tracking the API afterward; the UI shows **API unavailable** if
the API later goes down.

## Ports are already in use

Compose publishes `8080`–`8084`, `8090`, `5173`, `16686`, and `4318`. Find the listener:

```bash
# Linux
ss -ltnp | grep -E ':(8080|8081|8082|8083|8084|8090|5173|16686|4318)\b'

# macOS
lsof -nP -iTCP -sTCP:LISTEN | grep -E ':(8080|8081|8082|8083|8084|8090|5173|16686|4318)\b'

# Windows PowerShell
netstat -ano | findstr /R ":8080 :8081 :8082 :8083 :8084 :8090 :5173 :16686 :4318"
```

Stop the old TraceFlow stack (`docker compose down`) or the conflicting process. Avoid
changing only one published port: the dashboard's nginx proxy and the API's service URLs
assume the defaults.

## The dashboard says "API unavailable"

1. Check the API directly:
   ```bash
   curl -s http://localhost:8090/api/health
   ```
   A 503 means the API is running but cannot reach Jaeger. A connection error means the API
   is not running.
2. Check the same-origin path used by the Compose dashboard:
   ```bash
   curl -s http://localhost:5173/api/health
   ```
   If this fails while `:8090` works, the nginx proxy or the `traceflow-api` container is
   the problem. Check `docker compose logs dashboard traceflow-api` and confirm both
   containers are healthy.
3. If you are running `npm run dev`, Vite calls `http://localhost:8090` directly. Make sure
   the API is up, the browser origin is `http://localhost:5173` (or
   `http://127.0.0.1:5173`), and `CORS_ALLOWED_ORIGINS` includes it.
4. If you set `VITE_API_BASE_URL`, it is read when Vite starts. Restart the dev server after
   changing it. In the Compose dashboard, leave it unset so the SPA uses same-origin `/api`.
5. Opening `dashboard/dist/index.html` from the filesystem will not work: there is no nginx
   proxy and no API origin. Use Compose or the Vite dev server.

## The trace list is empty

TraceFlow deliberately shows only checkout and refund demo traces; health, config, and
traffic-control requests are filtered out.

1. Generate checkout traffic:
   ```bash
   curl -s -X POST "http://localhost:8090/api/demo/seed?count=5"
   ```
   Or use **Run checkout** on the overview.
2. Wait a few seconds. Spans are exported in batches; a trace that just finished may not be
   indexed yet.
3. Confirm Jaeger sees data independently. Open <http://localhost:16686>, choose a service
   such as `gateway`, and search the last hour.
4. Clear the dashboard filters: the trace page searches by trace ID and filters by service,
   scenario, duration, and status. An empty result can simply be a filter mismatch.
5. Remember the search window: the API queries the previous 24 hours.
6. The API can narrow the list by flow: `/api/traces?flow=checkout`, `?flow=refund`, or
   `?flow=all` (the default). The dashboard does not need the query parameter; it reads the
   same demo traces.

If Jaeger is empty too, the services are not exporting. Check
[Spans never reach Jaeger](#spans-never-reach-jaeger).

## The refund trace is missing

1. Run a refund and read the response:
   ```bash
   curl -s -X POST http://localhost:8090/api/demo/refund
   curl -s "http://localhost:8090/api/traces?flow=refund&limit=5"
   ```
   A 502 means the Gateway could not complete the refund; check
   `docker compose logs gateway order-service payment-service`.
2. Wait 2–5 seconds. The refund is a four-service flow, and each service exports its own
   OTLP batch. The trace detail page retries while the trace is being indexed.
3. Check the flow filter. `GET /api/traces` defaults to `flow=all`; a request with
   `flow=checkout` deliberately excludes refunds.
4. The refund appears in recent traces and the `/traces` list, but not in the overview's
   checkout latency and count metrics. An empty metric card is expected; it is not proof
   that the refund failed.
5. An API-triggered refund has 10 spans across 4 services. If you see only Gateway, Order,
   and Payment spans, the `traceflow-api` spans have not arrived yet or the request came
   from `POST http://localhost:8080/refund` instead.
6. Refunds ignore `payment.failure`, so a payment-failure scenario does not make a refund
   fail. Refunds still fail if a service is unreachable or returns an error.

## "Trace not found" right after checkout (not indexed yet)

The trace ID is valid but Jaeger has not indexed the first batch yet. This is normal for a
recent trace.

- Wait 2–5 seconds and refresh. The trace detail page retries briefly and then refetches
  recent traces automatically.
- Confirm the API can fetch it:
  ```bash
  curl -s http://localhost:8090/api/traces/<traceId>
  ```
- Trace IDs are 16 or 32 hexadecimal characters. A truncated or pasted ID returns 400.
- If the ID is old, it may have exceeded the 30-day Badger retention (`ttl.spans: 720h`).

## A trace has fewer than 16 spans

The normal API-triggered checkout has **about 16 spans / 6 services**. A direct gateway
checkout has **about 14 spans / 5 services**. Refunds are shorter by design: an
API-triggered refund has **10 spans / 4 services**, and a direct gateway refund has
**8 spans / 3 services**. Check what you are looking at:

- If the root is `gateway POST /checkout` with no `traceflow-api` spans, 14/5 is correct.
- If the root is `gateway POST /refund` or `traceflow-api POST /api/demo/refund`, the
  refund flow is expected: API → Gateway → Order → Payment, with no Auth or Inventory.
  The 10/4 or 8/3 shape is not a partial checkout, and Findings recognizes both refund
  shapes.
- If Auth failed, Order/Payment/Inventory are never called, so the trace is legitimately
  short. That is not a collection bug. The completeness heuristic may still flag
  **Still collecting spans** on this short-circuited trace; the missing downstream services
  are expected.
- If the trace is recent, look for the **Collecting spans…** badge or the **Still
  collecting spans** finding. Each service exports its own OTLP batch, so the waterfall
  can grow for a few seconds. Refresh; the detail page also refetches automatically.
- If spans are still missing after several seconds, check exports:
  ```bash
  docker compose logs --tail=200 gateway auth-service order-service payment-service
  docker compose logs --tail=200 traceflow-api
  ```
  A connection error to `jaeger:4318` points to the OTLP endpoint format or a Jaeger
  outage.

## Live traffic will not start

1. A 409 means a run is already active. Read the status and stop it before starting again:
   ```bash
   curl -s http://localhost:8090/api/demo/traffic
   curl -s -X DELETE http://localhost:8090/api/demo/traffic
   ```
   `DELETE` is idempotent; it returns the last status even when nothing was running.
2. Check the bounds. `ratePerSecond` is `0.2`–`5`, and `durationSeconds` is `10`–`900`.
   Both fields are optional; the defaults are `1` and `60`. A rate of `0` is invalid, not a
   stop command. Invalid input returns 400 with an `error` message.
3. A 404 or 405 from `/api/demo/traffic` means the running API build predates the generator.
   Rebuild and restart `traceflow-api`:
   ```bash
   docker compose build traceflow-api
   docker compose up -d --wait
   ```
4. A run stops at its duration, on `DELETE`, or when the API shuts down. It does not survive
   an API restart.
5. Check `generated`, `failed`, and `lastError` in the status. `generated` includes failed
   checkouts; `failed` is the error subset. A slow checkout lowers the effective rate
   because the generator runs checkouts sequentially.
6. Polling the status creates no traces. If no new traces appear after a start, inspect
   `lastError` and the service logs rather than assuming the generator is idle.

## Spans never reach Jaeger

Check the endpoint format first. The five business services expect `host:port`:

```text
Compose:  OTEL_EXPORTER_OTLP_ENDPOINT=jaeger:4318
Host run: OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4318
```

`traceflow-api` is the exception: it also accepts a full URL such as
`http://jaeger:4318`. Do not include `/v1/traces`; the OTLP/HTTP exporter appends it. Port
`4318` is OTLP/HTTP; `4317` is OTLP/gRPC and is not published by this Compose file.

Then check:

```bash
docker compose ps jaeger
curl -s http://localhost:16686/
docker compose logs --tail=200 jaeger
```

If you changed `infra/jaeger/config.yaml`, restart Jaeger:

```bash
docker compose restart jaeger
```

Validate the configuration before restarting if Jaeger will not start:

```bash
docker run --rm \
  -v "$PWD/infra/jaeger/config.yaml:/etc/jaeger/config.yaml:ro" \
  jaegertracing/jaeger:2.23.0 validate --config /etc/jaeger/config.yaml
```

## Trace history disappeared or persistence needs a reset

- `docker compose down` keeps the `jaeger-data` volume.
- `docker compose down -v` deletes the volume and all traces. The next startup recreates
  it.
- Simulator settings live in each service process. Restarting or recreating a service
  (`docker compose restart <service>`) restores its environment defaults; the Jaeger
  volume is separate and survives that restart.
- Retention is 30 days (`ttl.spans: 720h`); older spans are expired by Badger.
- If Jaeger logs permission errors under `/badger`, the one-shot `jaeger-data-init`
  container did not fix ownership. Recreate the volume with `docker compose down -v` and
  start again. This deletes trace history.

Badger is single-node demo storage. Do not scale the `jaeger` service beyond one replica,
and do not treat the volume as a backup.

## The map layout is wrong or stuck

The service map saves node positions in browser `localStorage`, separately for the desktop
and compact layouts.

- Use **Reset layout** on the map to clear the saved arrangement and restore the default.
  The button clears the current viewport's layout, not both layouts.
- The storage keys are `traceflow.map.positions.v1.desktop` and
  `traceflow.map.positions.v1.mobile`. Clearing site data for the dashboard origin also
  resets them.
- A saved layout is applied only when every current node has a saved position. After the
  service set changes, the map may fall back to the default; reset and rearrange it.
- Drag a node and release to save. To move with the keyboard, select a node first, then use
  the arrow keys (20 px) or Shift+arrow (60 px).
- Resizing across the compact breakpoint switches to the other saved layout. If the map
  looks unchanged, check which layout you are editing.
- Fit view only changes the camera; it does not change or clear saved positions.

## Cmd/Ctrl+K does nothing

The command palette listens on the dashboard page, so focus must be in the page rather than
the browser chrome.

- Click the page content, then press `Cmd+K` (macOS) or `Ctrl+K` (Linux/Windows). Pressing
  the shortcut again closes the palette.
- Some browsers reserve `Ctrl+K` for the address bar and may handle it before the page. If
  that happens, click the page and retry, or use `Cmd+K` on macOS.
- Escape closes the palette and returns focus to the previously focused control.
- If the shortcut still does nothing, check the browser console for a script error and make
  sure the dashboard image matches the API build (see
  [The dashboard looks half-styled after an update](#the-dashboard-looks-half-styled-after-an-update)).
- The palette needs the API for scenario and recent-trace entries, but navigation and the
  keyboard shortcut work even when those requests fail.

## The dashboard looks half-styled after an update

A stale dashboard image or a local `node_modules` tree that no longer matches
`package-lock.json` can leave old CSS or missing assets in the browser.

For the Compose stack, rebuild the dashboard image and wait for health:

```bash
docker compose build --no-cache dashboard
docker compose up -d --wait
```

For local development:

```bash
cd dashboard
npm ci
npm run build
```

Then hard-refresh the browser tab and check the console for failed asset requests. If only
fonts are missing, see the next section.

## Docker build fails or the dashboard cannot find `@fontsource-variable/*`

The dashboard self-hosts its fonts through `@fontsource-variable/*` packages declared in
`dashboard/package.json`. A local `node_modules` tree can drift from `package-lock.json`.

For a local build:

```bash
cd dashboard
rm -rf node_modules
npm ci
npm run build
```

For the Compose image, rebuild without stale layers:

```bash
docker compose build --no-cache dashboard
docker compose up -d --wait
```

If the Go images fail while downloading modules, check network/proxy settings and rebuild
the specific service with `docker compose build <service>`. `docker builder prune` can
clear the shared cache, but it removes cache for every project on the machine; use it only
when a normal rebuild does not help.

## Related docs

- [README](../README.md)
- [Demo lab](DEMO.md)
- [Infrastructure notes](../infra/README.md)
