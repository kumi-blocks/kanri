# Kanri

Binário do Kanri (管理, gestão), o plano de controle da Kumi: tenants e o ciclo de vida deles, o catálogo de planos, as licenças das instalações e o registro de tenants que os produtos leem. As decisões estão nos ADRs 09, 13, 39, 40 e 41 do repositório `architecture`.

## Objetivo

- Ser o dono do tenant: criação, contrato (plano e produtos), suspensão, reativação e encerramento com dois operadores.
- Publicar o estado inteiro de cada tenant no tópico compactado `kanri.tenant.v1`. Cada produto lê esse registro pela `kumi-tenancy` e recusa sozinho o tenant que não pode atender (ADR 02).
- Levar o estado do tenant ao Kagi, que cria e liga a organização e os apps de login.
- Manter o catálogo de planos, em versões que nunca mudam depois de publicadas.
- Guardar as licenças de cada instalação: rascunho a partir do contrato, registro do que foi assinado offline, histórico, cancelamento e download.
- Deixar o cliente ligar e desligar as extensões do próprio tenant.

O Kanri não guarda pessoas nem credenciais (são do Kagi) e não cria nada por tenant dentro dos produtos: os dados dos produtos ficam isolados por RLS na coluna `tid` (ADR 21).

| Deployment | `RUN_MODE` | O que roda |
|---|---|---|
| `platform-kanri-api` | `api` | as rotas `/kanri/v1/...` |
| `platform-kanri-worker` | `worker` | relay do outbox para `kanri.tenant.v1` e `kanri.audit.v1`, batimento a cada 30 s, aviso de tenant encerrado há mais de 90 dias com dados por apagar, conferência do tópico no início e a cada 10 min e reconciliação com o Kagi |

`RUN_MODE=all` roda os dois no mesmo processo. O `worker` cria o tópico do registro (compactado, 1 partição) e não sobe se ele existir com outra configuração; cria também `kanri.audit.v1` (3 partições, 7 dias) se ele não existir.

O batimento só sai quando o tópico tem a última versão de todo tenant. A conferência compara a versão do banco com a do tópico e publica de novo o que ficou para trás, inclusive um evento que o relay pôs em quarentena.

## Tipos de tenant

| `kind` | O que é | No `kanri.tenant.v1` |
|---|---|---|
| `saas` | cliente do nosso SaaS (padrão) | os produtos do contrato e as duas extensões com as janelas |
| `byoc` | cliente que roda a própria instalação; exige `contract_ends_on` | nenhum produto e só o `kiroku`, sempre ligado, para a trilha da conta |
| `platform` | a própria Kumi, com o id de `KANRI_PLATFORM_TENANT_ID` | o mesmo do `byoc` |

O tipo nunca muda. A linha `platform` nasce no início do processo, sem plano nem ciclo de vida, e fica fora da listagem de tenants.

## Extensões

Nagare e Kiroku são extensões, não produtos (ADR 41). Vêm com qualquer contrato: o plano só põe limites nelas, e uma extensão dentro de `products` é recusada. Um tenant `saas` novo nasce com as duas desligadas: o cliente liga o que usa. Enquanto o Kiroku não for ligado, o que as pessoas do cliente fazem não é registrado nem recuperado depois; os fatos do Kanri e os atos de operador entram sempre.

Só o admin do cliente liga e desliga, em `PUT /kanri/v1/tenant/extensions/{name}`, e a mudança vale 2 minutos depois. O operador da Kumi vê o estado e não tem rota para mudá-lo. No `byoc` e no `platform` elas não têm botão (`KANRI-0012`). O estado vai no registro como janelas `from`/`to`; janela fechada há mais de 30 dias sai, e há no máximo 100 por extensão.

## Licenças

O Kanri não assina (fase A do ADR 39). O caminho é:

1. `GET .../licenses/draft` entrega um zip com `claims.json` e, no `byoc`, `tenants.json`, montados do contrato.
2. A CLI assina offline: `kumi-license sign -draft draft.zip -out license.jwt KEY`.
3. `POST .../licenses/register` confere a assinatura com as chaves embutidas no binário, refaz as claims e o arquivo a partir da linha do tenant e recusa qualquer diferença (`KANRI-0009`). Do token só vêm o `license_id` e o `not_before`, este de até 7 dias atrás. A licença anterior vira substituída na mesma transação.
4. O operador ou o cliente baixa o pacote com `license.jwt` e `tenants.json`, nos bytes guardados. Os dois se instalam juntos.

A licença vence 30 dias depois do fim do contrato e nunca passa de 13 meses. Cancelar bloqueia o download e marca o histórico: o arquivo já instalado vale até vencer. A tabela `licenses` só recebe linhas; um trigger recusa alterar ou apagar.

## Auditoria

Toda mudança grava, na mesma transação, um fato `kanri.audit.recorded.v1` no outbox (ADR 23), que o Kiroku lê de `kanri.audit.v1`. O fato vai para a trilha do tenant alvo; o que não tem tenant alvo (planos) vai para a do tenant de plataforma. O ato de um operador da Kumi sobre um tenant de cliente vai para as duas, um fato em cada, com o bloco `operator` (`sub`, papel `kumi_operator`, motivo, MFA e, no encerramento, quem aprovou), nunca e-mail nem telefone; o nome do operador vai só no rótulo do ator da trilha da plataforma, e o cliente vê o ato e o id (ADR 27). Todo evento de licença, inclusive cada download, também vai para as duas, e na da plataforma sem o nome da pessoa do cliente. Ligar ou desligar uma extensão vai para a trilha do cliente, com o motivo. O ator vai nos headers `ce_actorid` e `ce_actortype`; os laços do `worker` agem como `system` `kanri`. O IP de quem chamou vai em `client_ip`, menos o de uma pessoa do cliente na trilha da plataforma. Não há mais tabela `audit_log`.

## Contrato

Code-first com huma (ADR 10). O documento `api/openapi/kanri.v1.yaml` é gerado do código: `make openapi` o reescreve e `make api-lint` falha quando ele está desatualizado, quando uma rota não tem exatamente um escopo ou quando um código do catálogo não é declarado por nenhuma rota. `platform-kanri openapi` imprime o mesmo documento, e `/kanri/v1/docs` o serve (`API_DOCS_MODE`).

## API

Quem pode chamar cada rota está no escopo dela (ADR 42), e a `kumi-auth` recusa os outros com 403 `KUMI-0004`. As rotas de operação são só de `operator`, uma pessoa do tenant da plataforma: um app não as chama, nem para ler. As rotas em `/kanri/v1/tenant` são de qualquer tenant e só alcançam o do token. Toda escrita exige `Idempotency-Key`. A matriz completa está em `api/openapi/kanri.v1.access.csv`.

Com `KUMI_INSTALLATION=byoc`, as rotas que agem sobre outro tenant (`tenant: customers`) não existem e respondem 404.

Com a marca `fresh_mfa` (ADR 40), a rota exige segundo fator nos últimos 10 minutos: sem ele responde 401 `KUMI-0002` com o desafio.

| Rota | Escopo | Observação |
|---|---|---|
| `POST /kanri/v1/plans`, `POST .../plans/{plan_id}/versions` | `kanri:plans:write` | `fresh_mfa`; versão publicada nunca muda |
| `GET /kanri/v1/plans`, `GET .../plans/{plan_id}` | `kanri:plans:read` | |
| `GET /kanri/v1/catalog` | `kanri:plans:read` | os produtos vendidos e as extensões, os nomes que uma versão de plano aceita |
| `POST /kanri/v1/tenants`, `PUT .../tenants/{tenant_id}/contract` | `kanri:tenants:write` | `fresh_mfa`; o tenant nasce em `provisioning` |
| `GET /kanri/v1/tenants`, `GET .../tenants/{tenant_id}` | `kanri:tenants:read` | paginação por `after` |
| `POST .../{tenant_id}/suspend`, `/reactivate`, `/close`, `/close/approve` | `kanri:tenants:lifecycle` | `fresh_mfa`; encerrar exige dois operadores em 24 h |
| `POST /kanri/v1/registry/republish` | `kanri:registry:write` | publica todos os tenants de novo |
| `GET /kanri/v1/licenses` | `kanri:licenses:read` | as que vencem em `expiring_within_days` (60), com as vencidas |
| `GET .../{tenant_id}/licenses`, `/licenses/draft`, `/licenses/{license_id}/package` | `kanri:licenses:read` | |
| `POST .../{tenant_id}/licenses/register`, `/licenses/{license_id}/cancel` | `kanri:licenses:issue` | `fresh_mfa` |
| `GET /kanri/v1/tenant` | `kanri:tenant:read` | o tenant do próprio token, para o cliente |
| `PUT /kanri/v1/tenant/extensions/{name}` | `kanri:extensions:write` | `fresh_mfa`; vale 2 min depois |
| `GET /kanri/v1/tenant/licenses`, `/licenses/{license_id}/package` | `kanri:tenant_licenses:read` | só as do próprio tenant |

O bloco `x-kumi-scopes` na raiz do contrato (ADR 32) declara cada escopo com descrição, rótulo da página do console (`en` e `pt`), quem pode chamar (`callers`), sobre qual tenant (`tenant`, ADR 42) e marcas, e é a fonte do catálogo do Kagi. Cada módulo declara os seus no `Register` (`ListScopes` em `tenants/httpapi`, `commercial/httpapi` e `licensing/httpapi`). O processo não sobe com escopo usado sem declaração, escopo declarado sem rota ou declaração que fere as regras 1 a 6 do ADR 42. `TestEveryRouteRefusesWhoItsScopeDoesNotTake` manda a toda rota um token de cada tipo de chamador, nas duas instalações, e `TestOnlyKumiAuthTellsCallersApart` reprova código que decide sozinho quem chama.

## Kagi

O Kanri chama `PUT /v1/tenants/{tenant_id}` no Kagi com `{status, products, version}`, com o escopo `kagi:tenants:apply`, que só o Kanri tem. `products` são os produtos do contrato mais as extensões que o tenant pode ter, ligadas ou não: ligar ou desligar uma não chama o Kagi. 2xx aplica; 409 com `applied_version` maior ou igual também. Falha faz recuo de 1 s até 5 min, com o erro em `identity.last_error`. Sem `KAGI_URL`, o Kanri avisa e um tenant novo fica em `provisioning`.

O Kanri prova quem é com a própria chave (`private_key_jwt`, ADR 42 seção 3), sem segredo partilhado. O anel `kanri-client` do `kumi-keys` assina, e a parte pública sai em `GET /.well-known/jwks.json`, sem token. O endereço é só do cluster: fica fora de `/kanri`, o único caminho da rota pública. O Kagi o lê de `KAGI_SERVICES` (`kanri=<endereço>`).

- **Primeira subida:** nenhum dos dois espera pelo outro. O provedor de chaves cria o anel, ou o ambiente o entrega (`local`). O Kanri tenta de novo até o Kagi responder, e o Kagi só busca as chaves quando o Kanri pede o primeiro token.
- **Rotação:** crie uma versão nova no anel. Ela entra no JWKS na hora e assina depois de 5 minutos, sem mudança no Kagi. Tire a antiga uma hora depois, o cache do JWKS no Kagi.
- **Chave vazada:** crie uma nova, tire a antiga do anel e revogue o `client_id` do Kanri em `kagi.access.v1`. O Kagi deixa de aceitar a antiga quando lê o JWKS de novo: no primeiro uso da nova, ou em até uma hora.

## Rodar

O perfil `local` (`config/local.env`) usa o Postgres e o Redpanda do ambiente de dev e precisa de `KUMI_DEV_HOST`. O banco e o tópico levam o sufixo `KUMI_DEV_USER`, que vem do usuário do sistema. O processo sobe em `:8150`.

```sh
make run              # build, migrate up e o processo, com KUMI_ENV=local
```

`make migrate` e `make migrate-status` rodam só as migrações. Com `DATABASE_APP_ROLE`, a migração dá a esse papel só as linhas das tabelas e recusa um papel com mais poder; o processo roda com ele (`DATABASE_URL`), e o dono só migra (`DATABASE_MIGRATION_URL`). `make openapi` regrava `api/openapi/kanri.v1.yaml` e a matriz `api/openapi/kanri.v1.access.csv`.

## Configuração

| Variável | Padrão | Uso |
|---|---|---|
| `DATABASE_URL` | obrigatória | Postgres do Kanri |
| `KUMI_INSTALLATION` | obrigatória | `saas` ou `byoc` (ADR 42). `byoc` não aceita `KAGI_URL` |
| `KANRI_PLATFORM_TENANT_ID` | obrigatória | `tid` dos operadores da Kumi |
| `KAFKA_BROKERS` | obrigatória | brokers do tópico do registro e do tópico de revogação do Kagi |
| `KANRI_TOPIC` | `kanri.tenant.v1` | tópico do registro |
| `KANRI_TOPIC_REPLICATION` | `3` | replicação na criação do tópico |
| `KANRI_RELAY_INTERVAL`, `KANRI_CHECKPOINT_EVERY`, `KANRI_TOPIC_AUDIT_EVERY`, `KANRI_IDENTITY_INTERVAL` | `1s`, `30s`, `10m`, `1s` | ciclos do `worker` |
| `KAGI_URL`, `KAGI_TOKEN_URL`, `KAGI_CLIENT_ID`, `KAGI_AUDIENCE`, `KAGI_TIMEOUT` | vazio, `kagi`, `5s` | cliente do Kagi; o `KAGI_CLIENT_ID` é `<tenant da plataforma>.kanri` |
| `KANRI_CLIENT_SIGNING_RING`, `KEYS_*` | `kanri-client` | anel da chave do Kanri e o provedor dele (`kumi-keys`), só com `KAGI_URL` |
| `AUTH_*` | | verificação do token (`kumi-auth/guard`). O `/readyz` só responde 200 depois de ler `kagi.access.v1`, que precisa existir |
| `API_DOCS_MODE` | `public` | `public`, `protected` ou `off` |
| `AUDIT_ACCESS_READS`, `AUDIT_SETTINGS_TOPIC`, `AUDIT_DEFAULT_READS` | `off`, `kiroku.settings.v1`, `sensitive` | registro de acesso para o Kiroku (`kumi-auth/accessaudit`); com `kiroku` lê a política de `KAFKA_BROKERS` |

Métricas do `worker`: `kanri_identity_pending`, `kanri_identity_oldest_pending_seconds`, `kanri_erasure_overdue` e `kanri_erasure_oldest_overdue_seconds`. As duas últimas contam os tenants encerrados cujo prazo de 90 dias venceu sem remoção (ADR 44): acima de zero pede alerta. O log do `worker` diz quais são.

## Testar

| Alvo | O que faz | Precisa de |
|---|---|---|
| `make test` | testes de unidade | |
| `make lint` | gofmt, `go vet`, golangci-lint, squawk nas migrações (`migrate-lint`) e o contrato igual ao do código (`api-lint`) | |
| `make test-integration` | integração em `tests/integration` | Docker |

O CI (`.github/workflows/ci.yml`) roda `make build lint test` em PR e em merge no `develop`. A integração roda pelo `integration.yml`, disparado à mão (`workflow_dispatch`).

Antes de todo push na `develop` que mude mais que Markdown, rode `make pre-push` com o Docker de pé, já com o `git pull --rebase` feito. Se a `develop` andar durante a rodada, faça o rebase e repita só quando os commits novos mexerem no código que a sua mudança usa ou altera. Ele roda o mesmo que o CI e mais as suítes que precisam de Docker (`make test-integration`, com o Kagi de `../kagi`). Essas o CI não roda, para poupar os minutos do Actions: o `integration.yml` só sobe à mão (`workflow_dispatch`). O `pre-push` também falha quando o código alcança uma vulnerabilidade publicada (`make vuln`, com o govulncheck) ou quando um commit novo traz um segredo (`make secrets`, com o gitleaks).

O `make contract-gate`, que o `pre-push` roda, compara o contrato com o da `develop` remota e recusa a quebra sem motivo. O motivo vai no fim da mensagem do commit que quebra: `Api-Breaking: <motivo>`.

`TestTheKanriAppliesATenantInARealKagiWithItsOwnKey` compila e sobe o Kagi de verdade quando `KANRI_E2E_KAGI_DIR` aponta para o repositório dele, como o `integration.yml` faz; sem ela, é pulado.

`make test-integration` sobe Postgres e Redpanda com Testcontainers e um Kagi falso fiel ao contrato acima. Cobre o ciclo de vida inteiro, a leitura do tópico por um produto (`kumi-tenancy/registry`), o digest do batimento, o tenant encerrado que passa dos 90 dias, a perda do tópico, a quarentena, a idempotência, as falhas do Kagi, a migração de um banco com tenants, as extensões, as licenças e o isolamento entre tenants.

`TestTheCLISignsTheDraft` leva o rascunho à CLI de verdade quando `KUMI_LICENSE_CLI` aponta para um binário do `kumi-license`; sem ela, é pulado.

## ADRs

- [09: O plano de controle](https://github.com/kumi-blocks/architecture/blob/develop/adr/09-plano-de-controle.md)
- [13: Kanri e o registro de tenants nos produtos](https://github.com/kumi-blocks/architecture/blob/develop/adr/13-kanri-e-registro-de-tenants.md)
- [21: Fim do Hashira: tenants pelo Kanri e RLS nos produtos](https://github.com/kumi-blocks/architecture/blob/develop/adr/21-fim-do-hashira-tenants-pelo-kanri-e-rls-nos-produtos.md)
- [04: Planos, cotas, rate limit e licença](https://github.com/kumi-blocks/architecture/blob/develop/adr/04-planos-cotas-licenca.md)
- [22: Chave de assinatura da licença e pacote do BYOC](https://github.com/kumi-blocks/architecture/blob/develop/adr/22-chave-da-licenca-e-pacote-do-byoc.md)
- [23: Kiroku, a trilha de auditoria do cliente](https://github.com/kumi-blocks/architecture/blob/develop/adr/23-kiroku-trilha-de-auditoria-do-cliente.md)
- [32: Escopos, profiles e áreas do console](https://github.com/kumi-blocks/architecture/blob/develop/adr/32-escopos-perfis-e-areas-do-console.md)
- [39: Licença emitida, renovada e guardada pelo Kanri; o formato continua JWS ES256](https://github.com/kumi-blocks/architecture/blob/develop/adr/39-licenca-emitida-e-guardada-pelo-kanri.md)
- [40: MFA recente em contrato, planos e licenças, imposta pela API](https://github.com/kumi-blocks/architecture/blob/develop/adr/40-mfa-recente-imposta-pela-api.md)
- [41: Nagare e Kiroku são extensões que o cliente liga e desliga](https://github.com/kumi-blocks/architecture/blob/develop/adr/41-nagare-e-kiroku-sao-extensoes.md)
- [42: Um padrão único de acesso](https://github.com/kumi-blocks/architecture/blob/develop/adr/42-padrao-unico-de-acesso.md)
- [10: Documentação de API](https://github.com/kumi-blocks/architecture/blob/develop/adr/10-documentacao-de-api.md)
