# This file

Only commands, code conventions and traps that the code does not show. What the product does, and why, goes in
`docs/domain-rules.md` or in an ADR, never here. Read `docs/domain-rules.md` before changing behavior. A new line here
must name something an agent would get wrong without it.

# Commands

- Every push to `develop` that changes more than Markdown needs `make pre-push` green, after `git pull --rebase`. If `develop` moved during the run, rebase, and repeat it only when the new commits touch code that your change uses or changes. It runs what the CI runs plus the Docker suites. The CI does not run those, so a push without it can break `develop` with no red check. Never add a `push` or `pull_request` trigger to `integration.yml`: Actions minutes are limited. It needs the sibling checkout of Kagi at `develop`.
- `make contract-gate` (in `pre-push`) refuses a commit that breaks the contract without a reason. Say it in the last lines of that commit's message, as `Api-Breaking: <reason>`, and never only to get past the check: first ask whether the break was meant.
- `make vuln` (govulncheck) and `make secrets` (gitleaks on the commits out of `develop`) are part of `pre-push`. In a container that blocks vuln.go.dev, build the database from the module `golang.org/x/vulndb` (`cmd/indexdb` over `data/osv`) and set `VULN_DB=file://<dir>`. A false positive of gitleaks gets `gitleaks:allow` on its line.
- Build and unit tests: `make build`, `make test`. One test: `go test ./internal/tenants/command -run TestName`.
- Lint: `make lint` (gofmt, vet, golangci-lint with the `integration` tag, squawk on `migrations/kanri`, contract check).
- Integration (Docker, Testcontainers: Postgres, Redpanda and a fake Kagi): `make test-integration`.
- Contract: `make openapi` rewrites `api/openapi/kanri.v1.yaml` and the access matrix `api/openapi/kanri.v1.access.csv`. `make api-lint` fails when it is stale.
- Run locally: `make run` (`KUMI_ENV=local`, needs `KUMI_DEV_HOST`). Migrations only: `make migrate`, `make migrate-status`.

# Conventions

- The contract is code-first with huma. Change the operation in `internal/*/httpapi`, then run `make openapi` and commit the YAML. Never edit `api/openapi/kanri.v1.yaml` by hand.
- Every route declares exactly one scope, and every scope is in the module's `ListScopes` with its `callers` and `tenant` (ADR 42). Never compare the tenant, the client or the amr of a token in a handler (`TestOnlyKumiAuthTellsCallersApart`). A change that widens the matrix needs a reason in the commit. A write that changes a tenant, a plan, an extension or a license is `fresh_mfa`.
- Every write requires `Idempotency-Key`.
- Every change writes its audit fact with `audit.Log`, in the same transaction as the change. Never put an e-mail or a phone in a fact.
- Queries on `licenses` always take `tenant_id`: Kanri has no RLS, so the SQL is what isolates tenants.
- Build a draft or a `tenants.json` from the tenant read from Postgres, with `registry.EncodeFile`. The license holds the hash of those bytes.
- Migrations go through squawk. A `-- squawk-ignore` needs a `-- reason: ...` line right above it.

# Gotchas

- The `worker` refuses to start when the registry topic exists with another configuration (it must be compacted, with 1 partition). Locally the topic is `kanri.tenant.v1.<KUMI_DEV_USER>`.
- Without `KAGI_URL` the `worker` only warns, and new tenants stay in `provisioning`. `config/local.env` leaves it empty.
- `TestTheCLISignsTheDraft` is skipped unless `KUMI_LICENSE_CLI` points to a `kumi-license` binary.
- `make test-integration` sets `DOCKER_HOST` from the current Docker context. Running `go test -tags integration` by hand may need it exported.
- With `KAGI_URL`, both the API and the worker need the same `KEYS_*`: the API publishes the ring `kanri-client` that the worker signs with.
- `TestTheKanriAppliesATenantInARealKagiWithItsOwnKey` is skipped unless `KANRI_E2E_KAGI_DIR` points to the Kagi repository.
- `go.mod` requires the libs by published version, with no `replace`. Bump them with tools `scripts/release/libs-bump.sh <version>`; try an unreleased libs change from a `go.work` outside the repos. CI uses `GOWORK=off`.

# Code rules

- Do not add per-tenant calls from a product to Kanri: products read the `kanri.tenant.v1` registry.
