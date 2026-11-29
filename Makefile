# TraceFlow developer tasks. Run from the repository root.
#
#   make up      start the Docker Compose stack and wait for health checks
#   make check   vet, test, and build every Go module plus the dashboard
#   make down    stop the stack

SERVICES := auth-service gateway inventory-service order-service payment-service traceflow-api

.PHONY: up down logs check test fmt clean dashboard-build dashboard-check

up:
	docker compose up -d --build --wait

down:
	docker compose down

logs:
	docker compose logs -f --tail=100

# Vet, test, and build each module, then test and build the dashboard.
check: $(addprefix check-,$(SERVICES)) dashboard-check

# Run the Go tests for each module, then test and build the dashboard.
test: $(addprefix test-,$(SERVICES)) dashboard-check

check-%:
	cd services/$* && go vet ./... && go test ./... && go build ./...

test-%:
	cd services/$* && go test ./...

dashboard-check:
	cd dashboard && npm test && npm run build

dashboard-build:
	cd dashboard && npm run build

fmt:
	gofmt -w $$(find services -name '*.go' -type f)

# Remove generated build outputs only. Tracked .exe files are left alone.
clean:
	@set -e; for service in $(SERVICES); do \
		for suffix in "" ".exe"; do \
			binary="services/$$service/$$service$$suffix"; \
			if [ -f "$$binary" ] && ! git ls-files --error-unmatch "$$binary" >/dev/null 2>&1; then \
				rm -f "$$binary"; \
				echo "removed $$binary"; \
			fi; \
		done; \
	done
	rm -rf dashboard/dist dashboard/tsconfig.tsbuildinfo
