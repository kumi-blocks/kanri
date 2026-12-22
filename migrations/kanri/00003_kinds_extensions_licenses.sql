-- +goose Up
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

-- reason: tenants has one row per customer, and the UPDATE below already holds every one of them in this transaction
-- squawk-ignore-file constraint-missing-not-valid, require-concurrent-index-creation

-- Nagare and Kiroku stop being products (ADR 41 section 1): a plan only limits them.
ALTER TABLE plan_versions ADD COLUMN extensions jsonb NOT NULL DEFAULT '{}';

UPDATE plan_versions SET
    extensions = (
        SELECT jsonb_object_agg(p.key, jsonb_build_object(
            'rate', p.value->'rate',
            'resource_limits', COALESCE(NULLIF(p.value->'resource_limits', 'null'), '{}')))
        FROM jsonb_each(products) p WHERE p.key IN ('nagare', 'kiroku')),
    products = products - 'nagare' - 'kiroku'
WHERE products ?| ARRAY['nagare', 'kiroku'];

ALTER TABLE tenants
    ADD COLUMN kind text NOT NULL DEFAULT 'saas',
    ADD COLUMN contract_ends_on date,
    ADD COLUMN extensions jsonb NOT NULL DEFAULT '{}';

-- What a tenant has keeps working: both extensions are on since it was created (ADR 41). The new version makes the
-- products take the record, and the audit of the topic publishes it, since it finds the topic behind.
UPDATE tenants SET
    extensions = (
        SELECT jsonb_object_agg(name, jsonb_build_object(
            'rate', products->name->'rate',
            'resource_limits', COALESCE(NULLIF(products->name->'resource_limits', 'null'), '{}'),
            'windows', jsonb_build_array(jsonb_build_object(
                'from', to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')))))
        FROM unnest(ARRAY['nagare', 'kiroku']) AS name),
    products = products - 'nagare' - 'kiroku',
    overrides = overrides - 'nagare' - 'kiroku',
    version = version + 1,
    updated_at = now()
WHERE removed_at IS NULL;

-- reason: a row written without its extensions would be a tenant with no trail; the binary before this one must fail instead
-- squawk-ignore ban-drop-default
ALTER TABLE tenants ALTER COLUMN extensions DROP DEFAULT;

-- reason: only the platform tenant has no plan (tenants_plan_check), which is created only after this migration
-- squawk-ignore ban-drop-not-null
ALTER TABLE tenants ALTER COLUMN plan_id DROP NOT NULL;
-- reason: the same as plan_id
-- squawk-ignore ban-drop-not-null
ALTER TABLE tenants ALTER COLUMN plan_version DROP NOT NULL;

ALTER TABLE tenants
    ADD CONSTRAINT tenants_kind_check CHECK (kind IN ('saas', 'byoc', 'platform')),
    ADD CONSTRAINT tenants_plan_check
        CHECK ((plan_id IS NULL) = (kind = 'platform') AND (plan_version IS NULL) = (kind = 'platform')),
    ADD CONSTRAINT tenants_contract_end_check CHECK (kind <> 'byoc' OR contract_ends_on IS NOT NULL);

CREATE UNIQUE INDEX tenants_one_platform_idx ON tenants (kind) WHERE kind = 'platform';

-- token and tenants_file are the exact bytes: the hash in the license is of the file as it was written, and jsonb would
-- write it another way.
CREATE TABLE licenses (
    id               uuid        PRIMARY KEY,
    tenant_id        uuid        NOT NULL REFERENCES tenants (id),
    kid              text        NOT NULL,
    claims           jsonb       NOT NULL,
    token            bytea       NOT NULL,
    tenants_file     bytea,
    not_before       timestamptz NOT NULL,
    expires_at       timestamptz NOT NULL,
    contract_ends_on date,
    origin           text        NOT NULL CHECK (origin IN ('registered', 'issued')),
    reason           text        NOT NULL,
    created_by       text        NOT NULL,
    created_at       timestamptz NOT NULL,
    superseded_by    uuid        REFERENCES licenses (id) DEFERRABLE INITIALLY DEFERRED,
    cancelled_at     timestamptz,
    cancelled_by     text,
    cancel_reason    text,
    CHECK ((cancelled_at IS NULL) = (cancelled_by IS NULL) AND (cancelled_at IS NULL) = (cancel_reason IS NULL))
);

CREATE INDEX licenses_tenant_idx ON licenses (tenant_id, created_at);
CREATE UNIQUE INDEX licenses_one_current_idx ON licenses (tenant_id) WHERE superseded_by IS NULL AND cancelled_at IS NULL;
CREATE INDEX licenses_expiry_idx ON licenses (expires_at) WHERE superseded_by IS NULL AND cancelled_at IS NULL;

-- A license is history: it is only superseded or cancelled, once, and never deleted (ADR 39 section 6).
-- +goose StatementBegin
CREATE FUNCTION refuse_license_change() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    allowed licenses;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        allowed := OLD;
        IF OLD.superseded_by IS NULL THEN
            allowed.superseded_by := NEW.superseded_by;
        END IF;
        IF OLD.cancelled_at IS NULL THEN
            allowed.cancelled_at := NEW.cancelled_at;
            allowed.cancelled_by := NEW.cancelled_by;
            allowed.cancel_reason := NEW.cancel_reason;
        END IF;
        IF NEW IS NOT DISTINCT FROM allowed THEN
            RETURN NEW;
        END IF;
    END IF;
    RAISE EXCEPTION 'kanri: licenses are append only, % refused', TG_OP USING ERRCODE = 'insufficient_privilege';
END
$$;
-- +goose StatementEnd

CREATE TRIGGER licenses_append_only BEFORE UPDATE OR DELETE ON licenses
    FOR EACH ROW EXECUTE FUNCTION refuse_license_change();
CREATE TRIGGER licenses_no_truncate BEFORE TRUNCATE ON licenses
    FOR EACH STATEMENT EXECUTE FUNCTION refuse_license_change();
