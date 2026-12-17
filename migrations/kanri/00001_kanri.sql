-- +goose Up
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

-- reason: plan versions, tenant counters and outbox attempts are small counters that never reach the int limit
-- squawk-ignore-file prefer-bigint-over-int

CREATE TABLE plans (
    id             text        PRIMARY KEY,
    name           text        NOT NULL,
    latest_version integer     NOT NULL DEFAULT 0,
    created_at     timestamptz NOT NULL
);

CREATE TABLE plan_versions (
    plan_id    text        NOT NULL REFERENCES plans (id),
    version    integer     NOT NULL,
    products   jsonb       NOT NULL,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (plan_id, version)
);

CREATE TABLE tenants (
    id                       uuid        PRIMARY KEY,
    name                     text        NOT NULL,
    status                   text        NOT NULL CHECK (status IN ('provisioning', 'active', 'suspended', 'closed')),
    status_reason            text,
    version                  bigint      NOT NULL,
    plan_id                  text        NOT NULL,
    plan_version             integer     NOT NULL,
    overrides                jsonb       NOT NULL DEFAULT '{}',
    products                 jsonb       NOT NULL,
    published_version        bigint      NOT NULL DEFAULT 0,
    identity_desired_version bigint      NOT NULL,
    identity_applied_version bigint      NOT NULL DEFAULT 0,
    identity_attempts        integer     NOT NULL DEFAULT 0,
    identity_next_attempt_at timestamptz NOT NULL,
    identity_pending_since   timestamptz,
    identity_last_error      text,
    closed_at                timestamptz,
    purge_after              timestamptz,
    removed_at               timestamptz,
    created_at               timestamptz NOT NULL,
    updated_at               timestamptz NOT NULL,
    FOREIGN KEY (plan_id, plan_version) REFERENCES plan_versions (plan_id, version)
);

CREATE INDEX tenants_identity_pending_idx ON tenants (identity_next_attempt_at)
    WHERE identity_desired_version > identity_applied_version;
CREATE INDEX tenants_purge_due_idx ON tenants (purge_after) WHERE status = 'closed' AND removed_at IS NULL;

CREATE TABLE close_requests (
    tenant_id    uuid        PRIMARY KEY REFERENCES tenants (id),
    requested_by text        NOT NULL,
    reason       text        NOT NULL,
    requested_at timestamptz NOT NULL,
    expires_at   timestamptz NOT NULL
);

-- The kumi-store outbox without RLS: Kanri is one platform schema, and the tenant topic needs one relay in one order.
CREATE TABLE outbox (
    id                uuid        PRIMARY KEY,
    tenant_id         uuid        NOT NULL,
    aggregate_type    text        NOT NULL,
    aggregate_id      text        NOT NULL,
    aggregate_version bigint      NOT NULL,
    event_type        text        NOT NULL,
    topic             text        NOT NULL,
    headers           jsonb       NOT NULL DEFAULT '{}',
    payload           bytea       NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    published_at      timestamptz,
    attempts          integer     NOT NULL DEFAULT 0,
    last_error        text
);

CREATE INDEX outbox_pending_idx ON outbox (created_at) WHERE published_at IS NULL;

CREATE TABLE idempotency_keys (
    subject      text        NOT NULL,
    operation    text        NOT NULL,
    key          text        NOT NULL,
    request_hash text        NOT NULL,
    response     jsonb       NOT NULL,
    created_at   timestamptz NOT NULL,
    PRIMARY KEY (subject, operation, key)
);

CREATE TABLE audit_log (
    id              uuid        PRIMARY KEY,
    occurred_at     timestamptz NOT NULL,
    actor_subject   text        NOT NULL,
    actor_client_id text,
    actor_tenant_id uuid,
    action          text        NOT NULL,
    target_type     text        NOT NULL,
    target_id       text        NOT NULL,
    reason          text,
    version         bigint,
    details         jsonb       NOT NULL DEFAULT '{}'
);

CREATE INDEX audit_log_target_idx ON audit_log (target_type, target_id, occurred_at);
