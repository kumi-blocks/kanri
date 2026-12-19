# Commands

- Build and unit tests: `make build`, `make test`. One test: `go test ./internal/tenants/command -run TestName`.
- Lint: `make lint` (gofmt, vet, golangci-lint with the `integration` tag, squawk on `migrations/kanri`, contract check).
- Integration (Docker, Testcontainers: Postgres, Redpanda and a fake Kagi): `make test-integration`.
- Contract: `make openapi` rewrites `api/openapi/kanri.v1.yaml`. `make api-lint` fails when it is stale.
- Run locally: `make run` (`KUMI_ENV=local`, needs `KUMI_DEV_HOST`). Migrations only: `make migrate`, `make migrate-status`.

# Conventions

- The contract is code-first with huma. Change the operation in `internal/*/httpapi`, then run `make openapi` and commit the YAML. Never edit `api/openapi/kanri.v1.yaml` by hand.
- Every route declares exactly one scope, and every scope is declared in the module's `ListScopes` (`x-kumi-scopes`, ADR 32). Operator routes are `platform_only`. `TestScopeBlockDeclaresExactlyTheScopesTheRoutesRequire` and `TestPlatformOnlyMarksTheScopesOfTheOperatorRoutes` enforce this.
- Every write requires `Idempotency-Key`.
- Every change writes its `kanri.audit.recorded.v1` fact to the outbox in the same transaction as the change. The `worker` relays it. There is no `audit_log` table.
- Audit facts never carry e-mail or phone. The operator block has `sub`, `name`, role, reason and MFA only.
- A published plan version never changes. Change a plan by publishing a new version.
- Migrations go through squawk. A `-- squawk-ignore` needs a `-- reason: ...` line right above it.

# Gotchas

- The `worker` refuses to start when the registry topic exists with another configuration (it must be compacted, with 1 partition). Locally the topic is `kanri.tenant.v1.<KUMI_DEV_USER>`.
- Without `KAGI_URL` the `worker` only warns, and new tenants stay in `provisioning`. `config/local.env` leaves it empty.
- `make test-integration` sets `DOCKER_HOST` from the current Docker context. Running `go test -tags integration` by hand may need it exported.
- `KAGI_CLIENT_SECRET` is read from the environment only, never from a profile file.
- `go.mod` requires the libs by published version, with no `replace`. Bump them with tools `scripts/release/libs-bump.sh <version>`; try an unreleased libs change from a `go.work` outside the repos. CI uses `GOWORK=off`.

# Boundaries

- Kanri owns the tenant, its contract and the plan catalog. Kagi owns people, apps, IdPs and keys. Kanri reaches Kagi only through `PUT /v1/tenants/{tenant_id}` with the desired state.
- Products learn tenant state only from the `kanri.tenant.v1` registry (`kumi-tenancy/registry`). Do not add per-tenant calls from a product to Kanri.
- Kanri creates nothing inside the products. Product data is isolated by RLS on `tid` (ADR 21).
- Operation routes accept only tokens of the platform tenant (`KANRI_PLATFORM_TENANT_ID`). Customers get only `GET /kanri/v1/tenant`.
