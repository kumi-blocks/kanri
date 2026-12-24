# Domain rules of Kanri

What the service does and must keep doing. The ADRs of `kumi-blocks/architecture` say why. Update this file in the
same commit that changes the behavior.

- Every route declares exactly one scope, and every scope is declared in the module's `ListScopes` (`x-kumi-scopes`, ADR 32) with its `callers` and `tenant` (ADR 42). `kumi-auth` decides who calls: never compare the tenant, the client or the amr of a token in a handler (`TestOnlyKumiAuthTellsCallersApart`). A change that widens the matrix needs a reason in the commit. Every write that changes a tenant, a plan, an extension or a license is `fresh_mfa` (ADR 40), which `kumi-auth` enforces. `TestEveryRouteRefusesWhoItsScopeDoesNotTake` checks every route against every caller, in both installations.
- Every change writes its `kanri.audit.recorded.v1` fact to the outbox in the same transaction as the change. The `worker` relays it. There is no `audit_log` table. What an operator does to a customer goes to both trails, the customer's and the platform's (`audit.Log` does it). So does every license event.
- Audit facts never carry e-mail or phone. The operator block has `sub`, role, reason, MFA and the approver only. The name of an operator goes to the platform's trail, never to the customer's, which knows the operator by the id (ADR 27).
- A published plan version never changes. Change a plan by publishing a new version.
- Nagare and Kiroku are extensions, never products (ADR 41). A plan only limits them. Only the customer's admin turns them on and off. Never add a way for an operator to do it.
- `licenses` is append only (a trigger refuses the rest), and its queries always take `tenant_id`: Kanri has no RLS, so the SQL is what isolates tenants.
- The heartbeat stops while any tenant has a version the topic does not have. The topic audit (at start and every 10 min) publishes it again.
- A closed tenant stays in the registry after its 90 days of retention. The deadline alone never publishes a tombstone: it would tell the products to forget a tenant whose data they still have (ADR 44). The `worker` only warns and counts it in `kanri_erasure_overdue`.
- Kanri owns the tenant, its contract, its extensions, its licenses and the plan catalog. It does not sign licenses: the `kumi-license` CLI does, offline. Kagi owns people, apps, IdPs and keys. Kanri reaches Kagi only through `PUT /v1/tenants/{tenant_id}` with the desired state, as `service:kanri`, proved by its own key.
- Products learn tenant state only from the `kanri.tenant.v1` registry (`kumi-tenancy/registry`). Do not add per-tenant calls from a product to Kanri.
- Kanri creates nothing inside the products. Product data is isolated by RLS on `tid` (ADR 21).
- Operation routes take only an operator, a person of the platform tenant. Everybody else gets only the routes under `/kanri/v1/tenant`, which reach the tenant of the token and no other.
