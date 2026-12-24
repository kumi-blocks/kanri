VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

SQUAWK_VERSION := 2.75.0
SQUAWK_ASSET := squawk-$(shell uname -s | tr '[:upper:]' '[:lower:]')-$(shell uname -m | sed -e 's/x86_64/x64/' -e 's/aarch64/arm64/')
SQUAWK_SHA256_squawk-darwin-arm64 := 7bf59e81ba20e523cf31bfad4cb2664fec300456bf9014b35cba6d49e5d5c5aa
SQUAWK_SHA256_squawk-darwin-x64 := d688d4940b29f08a138ffe5a133e781593d790c2b5f8f301865ddbcc4c90fc2f
SQUAWK_SHA256_squawk-linux-arm64 := 75deab7c0b2982f6806fdde1ba03d7505d06d5c906e34793d985177351d48b77
SQUAWK_SHA256_squawk-linux-x64 := def514307e277cb4cd3a9de2c5c7b8eb1b600d02466afe45266b55737a2d6cc0
SQUAWK := bin/squawk-$(SQUAWK_VERSION)
SQUAWK_CHECK := $(SQUAWK) -c migrations/.squawk.toml --reporter gcc
CHECK_IGNORE_REASONS := awk 'FNR == 1 { prev = "" } /^[[:space:]]*-- squawk-ignore/ && prev !~ /^[[:space:]]*-- reason: [^[:space:]]/ { printf "%s:%d: squawk-ignore needs a \"-- reason: ...\" line right above it\n", FILENAME, FNR; bad = 1 } { prev = $$0 } END { exit bad }'
MIGRATIONS := $(wildcard migrations/kanri/*.sql)

.PHONY: build test test-integration lint run migrate migrate-status migrate-lint openapi api-lint

build:
	go build -ldflags "-X main.version=$(VERSION)" -o bin/platform-kanri ./cmd/platform-kanri

test:
	go test -race -count=1 -cover ./...

test-integration: export DOCKER_HOST ?= $(shell docker context inspect --format '{{.Endpoints.docker.Host}}')
test-integration:
	go test -tags integration -race -count=1 -timeout 20m ./tests/integration/...

lint: migrate-lint api-lint
	test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)
	go vet -tags integration ./...
	golangci-lint run --build-tags integration ./...

run migrate migrate-status: export KUMI_ENV ?= local
run: build
	./bin/platform-kanri migrate up
	./bin/platform-kanri

migrate:
	go run ./cmd/platform-kanri migrate up

migrate-status:
	go run ./cmd/platform-kanri migrate status

migrate-lint: $(SQUAWK)
	$(SQUAWK_CHECK) $(MIGRATIONS)
	@$(CHECK_IGNORE_REASONS) $(MIGRATIONS)
	@echo "self-check: squawk must reject DROP COLUMN without squawk-ignore"
	@! $(SQUAWK_CHECK) migrations/testdata/drop_column_without_reason.sql
	@echo "self-check: a contract with reason and squawk-ignore passes"
	@$(SQUAWK_CHECK) migrations/testdata/drop_column_contract.sql
	@echo "self-check: squawk-ignore without reason is rejected"
	@! $(CHECK_IGNORE_REASONS) migrations/testdata/ignore_without_reason.sql
	@echo "migrate-lint ok"

$(SQUAWK):
	@test -n "$(SQUAWK_SHA256_$(SQUAWK_ASSET))" || (echo "no squawk release pinned for $(SQUAWK_ASSET)" && exit 1)
	mkdir -p bin
	curl -fsSL -o $@.tmp https://github.com/sbdchd/squawk/releases/download/v$(SQUAWK_VERSION)/$(SQUAWK_ASSET)
	echo "$(SQUAWK_SHA256_$(SQUAWK_ASSET))  $@.tmp" | shasum -a 256 -c -
	chmod +x $@.tmp
	mv $@.tmp $@

openapi:
	go test ./internal/platform/bootstrap -run TestCommitted -count=1 -update

api-lint:
	go test ./internal/platform/bootstrap -count=1

# vuln fails when the code reaches a published vulnerability, and not when go.mod only names it. Where vuln.go.dev is
# blocked, VULN_DB is the address of a copy (file://...).
GOVULNCHECK_VERSION := v1.11.0
VULN_DB ?= https://vuln.go.dev
.PHONY: vuln
vuln:
	GOWORK=off go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) -db $(VULN_DB) -tags integration ./...

# secrets looks for a secret in the commits that are not in develop yet: after the push it is public.
GITLEAKS_VERSION := v8.30.1
.PHONY: secrets
secrets:
	GOWORK=off go run github.com/zricethezav/gitleaks/v8@$(GITLEAKS_VERSION) git --no-banner --redact --log-opts origin/develop..HEAD .

# contract-gate refuses a change that breaks the contract of the remote develop, unless the commit that breaks it ends
# with "Api-Breaking: <reason>".
CONTRACT_GATE_VERSION := v0.0.0-20261224152335-6306220431c9
.PHONY: contract-gate
contract-gate:
	git fetch --quiet origin develop
	GOWORK=off go run github.com/kumi-blocks/tools/contract-gate@$(CONTRACT_GATE_VERSION) api/openapi/kanri.v1.yaml

# pre-push is the gate of develop: what the CI runs, plus the suites that need Docker, which the CI does not run.
# One case builds the real Kagi from KANRI_E2E_KAGI_DIR.
.PHONY: pre-push lint-version
pre-push: export KANRI_E2E_KAGI_DIR ?= $(abspath ../kagi)
pre-push: lint-version contract-gate build lint vuln secrets test test-integration

# Another version of the linter passes here and fails in the CI. Keep this one equal to go-ci.yml of the tools repository.
GOLANGCI_LINT_VERSION := 2.15.0
lint-version:
	@v="$$(golangci-lint version --short)"; test "$$v" = "$(GOLANGCI_LINT_VERSION)" || { echo "golangci-lint is $$v and the CI uses $(GOLANGCI_LINT_VERSION): go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v$(GOLANGCI_LINT_VERSION)"; exit 1; }
