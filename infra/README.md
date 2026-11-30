# Infrastructure

## Jaeger persistence (Badger)

`jaeger/config.yaml` is the Jaeger v2 all-in-one configuration. It stores traces in
Badger under `/badger`, backed by the Compose named volume `jaeger-data`, so traces
survive `docker compose down`, `docker compose restart`, and container re-creation.

- `jaeger-data-init` is a one-shot Alpine container. It creates `/badger/keys` and
  `/badger/values` on the volume and chowns them to `10001:10001`, which is the
  UID/GID the `jaegertracing/jaeger` image runs as. `jaeger` waits for it via
  `depends_on: condition: service_completed_successfully`.
- The config is mounted read-only; edit it on the host and restart `jaeger`
  (`docker compose restart jaeger`) to apply changes.
- Retention is 30 days (`ttl.spans: 720h` in `jaeger/config.yaml`). Badger drops
  expired span records during its periodic maintenance cycle.

### Reset traces

`docker compose down -v` deletes the `jaeger-data` volume (and trace history). The
next `docker compose up -d --wait` recreates it.

### Validate changes

```sh
docker run --rm \
  -v "$PWD/infra/jaeger/config.yaml:/etc/jaeger/config.yaml:ro" \
  jaegertracing/jaeger:2.23.0 validate --config /etc/jaeger/config.yaml

docker compose config --quiet
```

### Caveats

- Badger is single-node storage; do not scale `jaeger` beyond one replica.
- `jaeger-data-init` runs on each `docker compose up`, but if you start `jaeger`
  on its own, make sure `/badger` is writable by `10001:10001` first.
