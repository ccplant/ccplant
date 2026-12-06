.PHONY: backend-build backend-test frontend-install frontend-test frontend-build e2e-test e2e-build e2e-up e2e-down docs-install docs-dev docs-build chart-deps chart-test schedule-test webhook-test slackbot-test session-manager-test lint-policy verify-session-runner-allocation verify-session-runner-lifecycle verify-runner-allocation-coordination verify-session-allocation-request verify-provisioning-lifecycle-coordination verify-slackbot-routing verify-slack-worker-delivery test

HELM ?= helm

lint-policy:
	scripts/check-session-profile-policy-model.sh

verify-session-runner-allocation:
	verification/session_runner_allocation/verify.sh

verify-session-runner-lifecycle:
	verification/session_runner_lifecycle/verify.sh

verify-runner-allocation-coordination:
	verification/runner_allocation_coordination/verify.sh

verify-session-allocation-request:
	verification/session_allocation_request/verify.sh

verify-provisioning-lifecycle-coordination:
	verification/provisioning_lifecycle_coordination/verify.sh

verify-slackbot-routing:
	verification/slackbot_routing/verify.sh

verify-slack-worker-delivery:
	verification/slack_worker_delivery/verify.sh

.PHONY: k3s-up k3s-forward k3s-smoke k3s-down
k3s-up:
	bash scripts/local-k3s.sh up
k3s-forward:
	bash scripts/local-k3s.sh forward
k3s-smoke:
	bash scripts/smoke-k3s.sh
k3s-down:
	bash scripts/local-k3s.sh down

backend-build:
	$(MAKE) -C backend build

backend-test:
	cd backend && ./scripts/prepare-go-libsql.sh && go test ./...

frontend-install:
	cd frontend && bun install --frozen-lockfile

frontend-test:
	cd frontend && bun run type-check && bun run test

frontend-build:
	cd frontend && bun run build

e2e-test:
	cd e2e && go test ./...

e2e-build:
	cd e2e/frontend && bun install --frozen-lockfile && bun run build

e2e-up:
	docker compose -f compose.yaml -f e2e/compose.yaml up --build

e2e-down:
	docker compose -f compose.yaml -f e2e/compose.yaml down

docs-install:
	cd docs && bun install --frozen-lockfile

docs-dev:
	cd docs && bun run dev

docs-build:
	cd docs && bun run build

chart-deps:
	$(HELM) dependency build backend/helm/agentapi-proxy
	$(HELM) dependency build chart/ccplant

chart-test: chart-deps
	$(HELM) lint backend/helm/agentapi-proxy --strict
	$(HELM) template backend backend/helm/agentapi-proxy >/dev/null
	$(HELM) lint frontend/helm/agentapi-ui --strict
	$(HELM) template frontend frontend/helm/agentapi-ui >/dev/null
	$(HELM) lint chart/ccplant --strict
	$(HELM) template ccplant chart/ccplant >/dev/null
	HELM=$(HELM) ./scripts/test-helm-render.sh

# Deterministic vertical contract for schedule creation and execution. Repeating
# the backend scenario catches shared-state and ordering regressions without
# retrying failures.
schedule-test:
	cd backend && CGO_ENABLED=1 go test -race -run '^TestScheduleAcceptance_' -count=20 ./internal/modules/schedule
	cd frontend && bun run test -- src/app/components/__tests__/ScheduleListView.test.tsx

webhook-test:
	cd backend && CGO_ENABLED=1 go test -race -count=3 ./internal/modules/webhook/...
	cd frontend && bun run test -- src/app/components/__tests__/WebhookListView.test.tsx

slackbot-test:
	cd backend && CGO_ENABLED=1 go test -race -count=3 ./internal/modules/slackbot/...
	cd frontend && bun run test -- src/app/components/__tests__/SlackbotListView.test.tsx

session-manager-test:
	cd backend && CGO_ENABLED=1 go test -race -count=10 ./internal/modules/sessionmanager/...
	cd frontend && bun run test -- src/components/settings/__tests__/ExternalSessionManagerList.test.tsx

test: backend-test frontend-test chart-test
