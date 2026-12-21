-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Lane A: organization-owned trusted event sources and a durable tenant-scoped inbox.
-- Migration number is provisional until the Phase 6 migration integrator confirms D-14.
ALTER TABLE technical_identities
    ADD CONSTRAINT technical_identities_principal_org_unique UNIQUE (principal_kind, principal_id, org_id);

CREATE TABLE trigger_sources (
    organization_id text NOT NULL REFERENCES organizations(id) ON DELETE RESTRICT,
    source_id text NOT NULL CHECK (source_id <> ''),
    key_id text NOT NULL UNIQUE CHECK (key_id <> ''),
    principal_kind text NOT NULL DEFAULT 'service' CHECK (principal_kind = 'service'),
    principal_id text NOT NULL CHECK (principal_id <> ''),
    state text NOT NULL CHECK (state IN ('enabled','disabled','revoked')),
    revision bigint NOT NULL CHECK (revision > 0),
    rate_limit_per_minute integer NOT NULL CHECK (rate_limit_per_minute BETWEEN 1 AND 10000),
    mutation_id text NOT NULL CHECK (mutation_id <> ''),
    last_audit_event_id text NOT NULL REFERENCES critical_intents(event_id) ON DELETE RESTRICT,
    document jsonb NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (organization_id, source_id),
    FOREIGN KEY (principal_kind, principal_id, organization_id)
        REFERENCES technical_identities(principal_kind, principal_id, org_id) ON DELETE RESTRICT,
    CHECK (document->>'id' IS NOT DISTINCT FROM source_id),
    CHECK (document->>'organizationId' IS NOT DISTINCT FROM organization_id),
    CHECK (document->>'keyId' IS NOT DISTINCT FROM key_id),
    CHECK (document #>> '{principal,Kind}' IS NOT DISTINCT FROM 'service'),
    CHECK (document #>> '{principal,ID}' IS NOT DISTINCT FROM principal_id),
    CHECK (document #>> '{principal,OrgID}' IS NOT DISTINCT FROM organization_id),
    CHECK (document->>'state' IS NOT DISTINCT FROM state),
    CHECK (document->>'revision' IS NOT DISTINCT FROM revision::text),
    CHECK (document->>'mutationId' IS NOT DISTINCT FROM mutation_id),
    CHECK (document->>'lastAuditEventId' IS NOT DISTINCT FROM last_audit_event_id),
    CHECK (document->>'rateLimitPerMinute' IS NOT DISTINCT FROM rate_limit_per_minute::text)
);

CREATE INDEX trigger_sources_org_state_idx
    ON trigger_sources (organization_id, state, source_id);
CREATE TRIGGER trigger_sources_revision_fence
    AFTER INSERT OR UPDATE OR DELETE ON trigger_sources
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();

CREATE TABLE trigger_inbox (
    organization_id text NOT NULL REFERENCES organizations(id) ON DELETE RESTRICT,
    source_id text NOT NULL,
    trigger_id text NOT NULL CHECK (trigger_id <> ''),
    payload_digest text NOT NULL CHECK (payload_digest ~ '^sha256:[0-9a-f]{64}$'),
    receipt_id text NOT NULL UNIQUE CHECK (receipt_id <> ''),
    state text NOT NULL CHECK (state IN ('accepted','processing','completed','rejected')),
    document jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (organization_id, source_id, trigger_id),
    FOREIGN KEY (organization_id, source_id)
        REFERENCES trigger_sources (organization_id, source_id) ON DELETE RESTRICT,
    CHECK (document #>> '{receipt,OrganizationID}' IS NOT DISTINCT FROM organization_id),
    CHECK (document #>> '{receipt,SourceID}' IS NOT DISTINCT FROM source_id),
    CHECK (document #>> '{receipt,TriggerID}' IS NOT DISTINCT FROM trigger_id),
    CHECK (document #>> '{receipt,PayloadDigest}' IS NOT DISTINCT FROM payload_digest),
    CHECK (document #>> '{receipt,ID}' IS NOT DISTINCT FROM receipt_id),
    CHECK (document #>> '{receipt,State}' IS NOT DISTINCT FROM state),
    CHECK (COALESCE((document #>> '{receipt,sourceRevision}')::bigint, 0) > 0),
    CHECK (COALESCE(document #>> '{receipt,mappingDigest}', '') ~ '^sha256:[0-9a-f]{64}$'),
    CHECK (COALESCE(document #>> '{receipt,sourceAuditId}', '') <> ''),
    CHECK (COALESCE(document #>> '{receipt,sourcePrincipal,ID}', '') <> ''),
    CHECK (document #>> '{receipt,sourcePrincipal,Kind}' IS NOT DISTINCT FROM 'service'),
    CHECK (document #>> '{receipt,sourcePrincipal,OrgID}' IS NOT DISTINCT FROM organization_id),
    CHECK (COALESCE(document #>> '{receipt,sourcePrincipalAuditId}', '') <> '')
);

CREATE INDEX trigger_inbox_pending_idx
    ON trigger_inbox (created_at, organization_id, source_id, trigger_id)
    WHERE state IN ('accepted','processing');


CREATE FUNCTION kubron_trigger_source_lifecycle() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'trigger sources must be revoked, not deleted' USING ERRCODE='23514';
    END IF;
    IF NEW.organization_id <> OLD.organization_id OR NEW.source_id <> OLD.source_id OR
       NEW.source_id IS DISTINCT FROM OLD.source_id OR
       NEW.document->>'sourceType' IS DISTINCT FROM OLD.document->>'sourceType' OR
       NEW.document->>'createdAt' IS DISTINCT FROM OLD.document->>'createdAt' THEN
        RAISE EXCEPTION 'trigger source identity is immutable' USING ERRCODE='23514';
    END IF;
    IF OLD.state = 'revoked' THEN
        RAISE EXCEPTION 'revoked trigger source is terminal' USING ERRCODE='23514';
    END IF;
    IF NEW.revision <> OLD.revision + 1 THEN
        RAISE EXCEPTION 'trigger source revision must advance by one' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER trigger_source_lifecycle
    BEFORE UPDATE OR DELETE ON trigger_sources
    FOR EACH ROW EXECUTE FUNCTION kubron_trigger_source_lifecycle();

CREATE FUNCTION kubron_trigger_inbox_transition() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    old_epoch bigint;
    new_epoch bigint;
    old_lease timestamptz;
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'trigger inbox receipts are durable and cannot be deleted' USING ERRCODE='23514';
    END IF;
    IF NEW.organization_id <> OLD.organization_id OR NEW.source_id <> OLD.source_id OR
       NEW.trigger_id <> OLD.trigger_id OR NEW.payload_digest <> OLD.payload_digest OR
       NEW.receipt_id <> OLD.receipt_id OR NEW.document->'trigger' IS DISTINCT FROM OLD.document->'trigger' THEN
        RAISE EXCEPTION 'trigger inbox identity and event are immutable' USING ERRCODE='23514';
    END IF;
    IF OLD.state IN ('completed','rejected') THEN
        RAISE EXCEPTION 'terminal trigger receipt is immutable' USING ERRCODE='23514';
    END IF;
    old_epoch := COALESCE((OLD.document #>> '{receipt,FencingEpoch}')::bigint, 0);
    new_epoch := COALESCE((NEW.document #>> '{receipt,FencingEpoch}')::bigint, 0);
    IF NEW.state = 'processing' THEN
        IF NEW.document #>> '{receipt,LeaseOwner}' IS NULL OR NEW.document #>> '{receipt,LeaseOwner}' = '' OR
           NEW.document #>> '{receipt,LeaseUntil}' IS NULL OR new_epoch <> old_epoch + 1 THEN
            RAISE EXCEPTION 'invalid trigger inbox lease transition' USING ERRCODE='23514';
        END IF;
        IF OLD.state = 'processing' THEN
            old_lease := NULLIF(OLD.document #>> '{receipt,LeaseUntil}', '')::timestamptz;
            IF old_lease IS NULL OR old_lease > clock_timestamp() THEN
                RAISE EXCEPTION 'trigger inbox lease is still active' USING ERRCODE='23514';
            END IF;
        ELSIF OLD.state <> 'accepted' THEN
            RAISE EXCEPTION 'invalid trigger inbox claim state' USING ERRCODE='23514';
        END IF;
    ELSIF NEW.state IN ('completed','rejected') THEN
        IF OLD.state <> 'processing' OR new_epoch <> old_epoch OR
           NEW.document #>> '{receipt,LeaseOwner}' IS DISTINCT FROM '' THEN
            RAISE EXCEPTION 'invalid trigger inbox terminal transition' USING ERRCODE='23514';
        END IF;
    ELSE
        RAISE EXCEPTION 'invalid trigger inbox state transition' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER trigger_inbox_transition
    BEFORE UPDATE OR DELETE ON trigger_inbox
    FOR EACH ROW EXECUTE FUNCTION kubron_trigger_inbox_transition();


CREATE TABLE trigger_source_rate_limits (
    organization_id text NOT NULL,
    source_id text NOT NULL,
    window_start timestamptz NOT NULL,
    request_count integer NOT NULL CHECK (request_count >= 0),
    PRIMARY KEY (organization_id, source_id),
    FOREIGN KEY (organization_id, source_id)
        REFERENCES trigger_sources (organization_id, source_id) ON DELETE CASCADE
);

CREATE FUNCTION kubron_trigger_source_insert_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.state = 'revoked' OR NEW.revision <> 1 THEN
        RAISE EXCEPTION 'new trigger source must start at revision one and cannot be revoked' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER trigger_source_insert_guard
    BEFORE INSERT ON trigger_sources
    FOR EACH ROW EXECUTE FUNCTION kubron_trigger_source_insert_guard();

CREATE FUNCTION kubron_trigger_inbox_insert_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.state <> 'accepted' OR
       COALESCE((NEW.document #>> '{receipt,FencingEpoch}')::bigint, 0) <> 0 OR
       NEW.document #>> '{receipt,LeaseOwner}' <> '' THEN
        RAISE EXCEPTION 'new trigger inbox receipt must be accepted and unclaimed' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER trigger_inbox_insert_guard
    BEFORE INSERT ON trigger_inbox
    FOR EACH ROW EXECUTE FUNCTION kubron_trigger_inbox_insert_guard();

-- TRUNCATE does not fire row triggers. Migration 0032 installed kubron_fence_truncate() for the
-- other fenced tables and trigger_sources joins them here (this proposal owns the trigger).
CREATE TRIGGER trigger_sources_revision_fence_truncate
    BEFORE TRUNCATE ON trigger_sources
    FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();

-- The inbox is the durable receipt/dedup evidence of accepted events: erasing it would let a
-- replayed event be accepted again. Migration 0033 owns kubron_forbid_truncate_evidence();
-- this proposal owns the trigger.
CREATE TRIGGER trigger_inbox_no_truncate
    BEFORE TRUNCATE ON trigger_inbox
    FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
