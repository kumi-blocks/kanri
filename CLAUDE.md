# Commands

- Build and unit tests: `make build`, `make test`. One test: `go test ./internal/tenants/command -run TestName`.
- Lint: `make lint` (gofmt, vet, golangci-lint with the `integration` tag, squawk on `migrations/kanri`, contract check).
- Integration (Docker, Testcontainers: Postgres, Redpanda and a fake Kagi): `make test-integration`.
- Contract: `make openapi` rewrites `api/openapi/kanri.v1.yaml` and the access matrix `api/openapi/kanri.v1.access.csv`. `make api-lint` fails when it is stale.
- Run locally: `make run` (`KUMI_ENV=local`, needs `KUMI_DEV_HOST`). Migrations only: `make migrate`, `make migrate-status`.

# Conventions

- The contract is code-first with huma. Change the operation in `internal/*/httpapi`, then run `make openapi` and commit the YAML. Never edit `api/openapi/kanri.v1.yaml` by hand.
- Every route declares exactly one scope, and every scope is declared in the module's `ListScopes` (`x-kumi-scopes`, ADR 32) with its `callers` and `tenant` (ADR 42). `kumi-auth` decides who calls: never compare the tenant, the client or the amr of a token in a handler (`TestOnlyKumiAuthTellsCallersApart`). A change that widens the matrix needs a reason in the commit. Every write that changes a tenant, a plan, an extension or a license is `fresh_mfa` (ADR 40), which `kumi-auth` enforces. `TestEveryRouteRefusesWhoItsScopeDoesNotTake` checks every route against every caller, in both installations.
- Every write requires `Idempotency-Key`.
- Every change writes its `kanri.audit.recorded.v1` fact to the outbox in the same transaction as the change. The `worker` relays it. There is no `audit_log` table. What an operator does to a customer goes to both trails, the customer's and the platform's (`audit.Log` does it). So does every license event.
- Audit facts never carry e-mail or phone. The operator block has `sub`, role, reason, MFA and the approver only.
- A published plan version never changes. Change a plan by publishing a new version.
- Nagare and Kiroku are extensions, never products (ADR 41). A plan only limits them. Only the customer's admin turns them on and off. Never add a way for an operator to do it.
- `licenses` is append only (a trigger refuses the rest), and its queries always take `tenant_id`: Kanri has no RLS, so the SQL is what isolates tenants.
- Build a draft or a `tenants.json` from the tenant read from Postgres, with `registry.EncodeFile`. The license holds the hash of those bytes.
- Migrations go through squawk. A `-- squawk-ignore` needs a `-- reason: ...` line right above it.

# Gotchas

- The `worker` refuses to start when the registry topic exists with another configuration (it must be compacted, with 1 partition). Locally the topic is `kanri.tenant.v1.<KUMI_DEV_USER>`.
- Without `KAGI_URL` the `worker` only warns, and new tenants stay in `provisioning`. `config/local.env` leaves it empty.
- The heartbeat stops while any tenant has a version the topic does not have. The topic audit (at start and every 10 min) publishes it again.
- `TestTheCLISignsTheDraft` is skipped unless `KUMI_LICENSE_CLI` points to a `kumi-license` binary.
- `make test-integration` sets `DOCKER_HOST` from the current Docker context. Running `go test -tags integration` by hand may need it exported.
- With `KAGI_URL`, both the API and the worker need the same `KEYS_*`: the API publishes the ring `kanri-client` that the worker signs with.
- `TestTheKanriAppliesATenantInARealKagiWithItsOwnKey` is skipped unless `KANRI_E2E_KAGI_DIR` points to the Kagi repository.
- `go.mod` requires the libs by published version, with no `replace`. Bump them with tools `scripts/release/libs-bump.sh <version>`; try an unreleased libs change from a `go.work` outside the repos. CI uses `GOWORK=off`.

# Boundaries

- Kanri owns the tenant, its contract, its extensions, its licenses and the plan catalog. It does not sign licenses: the `kumi-license` CLI does, offline. Kagi owns people, apps, IdPs and keys. Kanri reaches Kagi only through `PUT /v1/tenants/{tenant_id}` with the desired state, as `service:kanri`, proved by its own key.
- Products learn tenant state only from the `kanri.tenant.v1` registry (`kumi-tenancy/registry`). Do not add per-tenant calls from a product to Kanri.
- Kanri creates nothing inside the products. Product data is isolated by RLS on `tid` (ADR 21).
- Operation routes take only an operator, a person of the platform tenant. Everybody else gets only the routes under `/kanri/v1/tenant`, which reach the tenant of the token and no other.
