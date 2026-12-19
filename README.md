# platform-kanri

Binário do Kanri, o plano de controle da Kumi: tenants e o ciclo de vida deles, o catálogo de planos e o registro de tenants que os produtos leem. As decisões estão no ADR 09 e no ADR 13 do repositório `architecture`.

## Objetivo

- Ser o dono do tenant: criação, contrato (plano e produtos), suspensão, reativação e encerramento com dois operadores.
- Publicar o estado inteiro de cada tenant no tópico compactado `kanri.tenant.v1`. Cada produto lê esse registro pela `kumi-tenancy` e recusa sozinho o tenant que não pode atender (ADR 02).
- Levar o estado do tenant ao Kagi, que cria e liga a organização e os apps de login.
- Manter o catálogo de planos, em versões que nunca mudam depois de publicadas.

O Kanri não guarda pessoas nem credenciais (são do Kagi) e não cria nada por tenant dentro dos produtos: os dados dos produtos ficam isolados por RLS na coluna `tid` (ADR 21).

| Deployment | `RUN_MODE` | O que roda |
|---|---|---|
| `platform-kanri-api` | `api` | as rotas `/kanri/v1/...` |
| `platform-kanri-worker` | `worker` | relay do outbox para `kanri.tenant.v1` e `kanri.audit.v1`, batimento a cada 30 s, remoção 90 dias após o encerramento, conferência do tópico a cada 10 min e reconciliação com o Kagi |

`RUN_MODE=all` roda os dois no mesmo processo. O `worker` cria o tópico do registro (compactado, 1 partição) e não sobe se ele existir com outra configuração; cria também `kanri.audit.v1` (3 partições, 7 dias) se ele não existir.

## Auditoria

Toda mudança grava, na mesma transação, um fato `kanri.audit.recorded.v1` no outbox (ADR 23), que o Kiroku lê de `kanri.audit.v1`. O fato vai para a trilha do tenant alvo; o que não tem tenant alvo (planos) vai para a do tenant de plataforma. Quando um operador da Kumi age sobre um tenant de cliente, o fato leva o bloco `operator` (`sub`, nome do claim `name`, papel `kumi_operator`, motivo, MFA e, no encerramento, quem aprovou), nunca e-mail nem telefone. O ator vai nos headers `ce_actorid` e `ce_actortype`; os laços do `worker` agem como `system` `kanri`. Não há mais tabela `audit_log`.

Todo tenant com algum produto recebe `nagare` e `kiroku` incluídos.

## Contrato

Code-first com huma (ADR 10). O documento `api/openapi/kanri.v1.yaml` é gerado do código: `make openapi` o reescreve e `make api-lint` falha quando ele está desatualizado, quando uma rota não tem exatamente um escopo ou quando um código do catálogo não é declarado por nenhuma rota. `platform-kanri openapi` imprime o mesmo documento, e `/kanri/v1/docs` o serve (`API_DOCS_MODE`).

## API

As rotas de operação só aceitam token do tenant de plataforma (`KANRI_PLATFORM_TENANT_ID`); um token de cliente recebe 403 `KANRI-0001`. Toda escrita exige `Idempotency-Key`.

| Rota | Escopo | Observação |
|---|---|---|
| `POST /kanri/v1/plans`, `POST .../plans/{plan_id}/versions` | `kanri:plans:write` | versão publicada nunca muda |
| `GET /kanri/v1/plans`, `GET .../plans/{plan_id}` | `kanri:plans:read` | |
| `POST /kanri/v1/tenants`, `PUT .../tenants/{tenant_id}/contract` | `kanri:tenants:write` | o tenant nasce em `provisioning` |
| `GET /kanri/v1/tenants`, `GET .../tenants/{tenant_id}` | `kanri:tenants:read` | paginação por `after` |
| `POST .../{tenant_id}/suspend`, `/reactivate`, `/close`, `/close/approve` | `kanri:tenants:lifecycle` | exige `mfa` no `amr`; encerrar exige dois operadores em 24 h |
| `POST /kanri/v1/registry/republish` | `kanri:registry:write` | publica todos os tenants de novo |
| `GET .../tenants/{tenant_id}/registry-file` | `kanri:licenses:read` | o `tenants.json` do BYOC (`TENANCY_FEED=file`) |
| `GET /kanri/v1/tenant` | `kanri:tenant:read` | o tenant do próprio token, para o cliente |

O bloco `x-kumi-scopes` na raiz do contrato (ADR 32) declara cada escopo com descrição, rótulo da página do console (`en` e `pt`) e marcas, e é a fonte do catálogo do Kagi. Cada módulo declara os seus no `Register` (`ListScopes` em `tenants/httpapi` e `commercial/httpapi`). Todo escopo das rotas de operador (`KANRI-0001`) é `platform_only`, e `kanri:tenants:lifecycle` também é `step_up`. `TestScopeBlockDeclaresExactlyTheScopesTheRoutesRequire` reprova escopo usado sem declaração e escopo declarado sem rota, e `TestPlatformOnlyMarksTheScopesOfTheOperatorRoutes` amarra a marca às rotas de operador.

## Kagi

O Kanri chama `PUT /v1/tenants/{tenant_id}` no Kagi com `{status, products, version}` (client credentials, escopo `kagi:tenants:write`). 2xx aplica; 409 com `applied_version` maior ou igual também. Falha faz recuo de 1 s até 5 min, com o erro em `identity.last_error`. Sem `KAGI_URL`, o `worker` avisa e um tenant novo fica em `provisioning`.

## Rodar

O perfil `local` (`config/local.env`) usa o Postgres e o Redpanda do ambiente de dev e precisa de `KUMI_DEV_HOST`. O banco e o tópico levam o sufixo `KUMI_DEV_USER`, que vem do usuário do sistema. O processo sobe em `:8150`.

```sh
make run              # build, migrate up e o processo, com KUMI_ENV=local
```

`make migrate` e `make migrate-status` rodam só as migrações. `make openapi` regrava `api/openapi/kanri.v1.yaml`. O segredo do cliente do Kagi (`KAGI_CLIENT_SECRET`) vem só do ambiente.

## Configuração

| Variável | Padrão | Uso |
|---|---|---|
| `DATABASE_URL` | obrigatória | Postgres do Kanri |
| `KANRI_PLATFORM_TENANT_ID` | obrigatória | `tid` dos operadores da Kumi |
| `KAFKA_BROKERS` | obrigatória no `worker` | brokers do tópico |
| `KANRI_TOPIC` | `kanri.tenant.v1` | tópico do registro |
| `KANRI_TOPIC_REPLICATION` | `3` | replicação na criação do tópico |
| `KANRI_RELAY_INTERVAL`, `KANRI_CHECKPOINT_EVERY`, `KANRI_TOPIC_AUDIT_EVERY`, `KANRI_IDENTITY_INTERVAL` | `1s`, `30s`, `10m`, `1s` | ciclos do `worker` |
| `KAGI_URL`, `KAGI_TOKEN_URL`, `KAGI_CLIENT_ID`, `KAGI_CLIENT_SECRET`, `KAGI_AUDIENCE`, `KAGI_TIMEOUT` | vazio, `kagi`, `5s` | cliente do Kagi; o segredo só por variável de ambiente |
| `AUTH_*` | | verificação do token (`kumi-auth`) |
| `API_DOCS_MODE` | `public` | `public`, `protected` ou `off` |
| `AUDIT_ACCESS_READS`, `AUDIT_SETTINGS_TOPIC`, `AUDIT_DEFAULT_READS` | `off`, `kiroku.settings.v1`, `sensitive` | registro de acesso para o Kiroku (`kumi-auth/accessaudit`); com `kiroku` lê a política de `KAFKA_BROKERS` |

Métricas do `worker`: `kanri_identity_pending` e `kanri_identity_oldest_pending_seconds`.

## Testar

| Alvo | O que faz | Precisa de |
|---|---|---|
| `make test` | testes de unidade | |
| `make lint` | gofmt, `go vet`, golangci-lint, squawk nas migrações (`migrate-lint`) e o contrato igual ao do código (`api-lint`) | |
| `make test-integration` | integração em `tests/integration` | Docker |

O CI (`.github/workflows/ci.yml`) roda `make build lint test` em PR e em merge no `develop`, com a `libs` clonada ao lado. A integração roda pelo `integration.yml`, disparado à mão (`workflow_dispatch`).

`make test-integration` sobe Postgres e Redpanda com Testcontainers e um Kagi falso fiel ao contrato acima. Cobre o ciclo de vida inteiro, a leitura do tópico por um produto (`kumi-tenancy/registry`), o digest do batimento, a remoção após 90 dias, a perda do tópico, a idempotência e as falhas do Kagi.

## ADRs

- [09: O plano de controle](https://github.com/kumi-blocks/architecture/blob/develop/adr/09-plano-de-controle.md)
- [13: Kanri e o registro de tenants nos produtos](https://github.com/kumi-blocks/architecture/blob/develop/adr/13-kanri-e-registro-de-tenants.md)
- [21: Fim do Hashira: tenants pelo Kanri e RLS nos produtos](https://github.com/kumi-blocks/architecture/blob/develop/adr/21-fim-do-hashira-tenants-pelo-kanri-e-rls-nos-produtos.md)
- [04: Planos, cotas, rate limit e licença](https://github.com/kumi-blocks/architecture/blob/develop/adr/04-planos-cotas-licenca.md)
- [22: Chave de assinatura da licença e pacote do BYOC](https://github.com/kumi-blocks/architecture/blob/develop/adr/22-chave-da-licenca-e-pacote-do-byoc.md)
- [23: Kiroku, a trilha de auditoria do cliente](https://github.com/kumi-blocks/architecture/blob/develop/adr/23-kiroku-trilha-de-auditoria-do-cliente.md)
- [32: Escopos, profiles e áreas do console](https://github.com/kumi-blocks/architecture/blob/develop/adr/32-escopos-perfis-e-areas-do-console.md)
- [10: Documentação de API](https://github.com/kumi-blocks/architecture/blob/develop/adr/10-documentacao-de-api.md)
