-- Who changed what, in a hash chain, and the security events that are not changes.
-- Design: docs/DATABASE_SCHEMA.md, sections 2.4, 4.9 and 8.3; docs/SECURITY.md, section 14.1.

-- No foreign keys: a row must be writable about any row and must outlive it.
CREATE TABLE audit_logs (
    id          uuid        PRIMARY KEY,
    seq         bigint      NOT NULL UNIQUE,
    actor_type  text        NOT NULL CHECK (actor_type IN ('user', 'staff', 'system')),
    actor_id    uuid,
    org_id      uuid,
    action      text        NOT NULL CHECK (action <> ''),
    target_type text        NOT NULL CHECK (target_type <> ''),
    target_id   text,
    ip          inet,
    user_agent  text,
    before      jsonb       CHECK (jsonb_typeof(before) = 'object'),
    after       jsonb       CHECK (jsonb_typeof(after) = 'object'),
    prev_hash   bytea       NOT NULL,
    row_hash    bytea       NOT NULL,
    created_at  timestamptz NOT NULL,
    CONSTRAINT audit_logs_actor_check CHECK ((actor_type = 'system') = (actor_id IS NULL))
);

CREATE INDEX ON audit_logs (org_id, id DESC) WHERE org_id IS NOT NULL;
CREATE INDEX ON audit_logs (actor_type, actor_id, id DESC);
CREATE INDEX ON audit_logs (target_type, target_id);

-- The canonical serialisation: every column but the hashes, in the order below, each as
-- "<length in bytes>:<text>", and "-" for null. The time is in microseconds since 1970, an
-- address and a JSON value are the text that PostgreSQL gives. The verification job
-- computes the same outside the database; it does not call this function.
CREATE FUNCTION audit_row_hash(r audit_logs) RETURNS bytea LANGUAGE sql STABLE
    SET search_path = pg_catalog, pg_temp AS $$
    SELECT sha256(r.prev_hash || convert_to(string_agg(coalesce(octet_length(v) || ':' || v, '-'), '' ORDER BY n), 'UTF8'))
      FROM unnest(ARRAY[r.seq::text, r.id::text, r.actor_type, r.actor_id::text, r.org_id::text, r.action,
                        r.target_type, r.target_id, r.ip::text, r.user_agent, r.before::text, r.after::text,
                        (extract(epoch FROM r.created_at) * 1000000)::bigint::text])
           WITH ORDINALITY AS field (v, n)
$$;

-- The end of the chain: one row, which every insert locks until its transaction ends. It is a
-- row and not an advisory lock, because every role may take an advisory lock, the read-only
-- one included, and could stop all work that is audited. No role but the owner sees it.
CREATE TABLE audit_chain (
    one      boolean PRIMARY KEY DEFAULT true CHECK (one),
    seq      bigint  NOT NULL,
    row_hash bytea   NOT NULL
);
INSERT INTO audit_chain (seq, row_hash) VALUES (0, decode(repeat('00', 32), 'hex'));

-- Every insert waits for the one before it, so the audit row belongs at the end of a
-- transaction. The writer chooses neither the position, nor the time, nor the hashes. The
-- function has the rights of the owner, for the sake of audit_chain.
CREATE FUNCTION chain_audit_row() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    SELECT seq + 1, row_hash INTO STRICT NEW.seq, NEW.prev_hash FROM public.audit_chain FOR UPDATE;
    NEW.created_at := clock_timestamp();
    NEW.row_hash := public.audit_row_hash(NEW);
    UPDATE public.audit_chain SET seq = NEW.seq, row_hash = NEW.row_hash;
    RETURN NEW;
END $$;

CREATE TRIGGER chain BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION chain_audit_row();
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON audit_logs
    FOR EACH STATEMENT EXECUTE FUNCTION reject_change();

-- The heads that were written outside the database. The proof is the copy outside, because
-- whoever can rewrite the log can rewrite this list. The list serves in one direction only: a
-- head in it that the copy lacks shows that the copy was lost or cut. It never tells the export
-- job where it stands: any process of BDRouter can add a row here.
CREATE TABLE audit_head_exports (
    seq         bigint      PRIMARY KEY REFERENCES audit_logs (seq),
    row_hash    bytea       NOT NULL CHECK (octet_length(row_hash) = 32),
    exported_at timestamptz NOT NULL DEFAULT now()
);

CREATE TRIGGER append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON audit_head_exports
    FOR EACH STATEMENT EXECUTE FUNCTION reject_change();

CREATE TABLE security_events (
    id         uuid        PRIMARY KEY,
    kind       text        NOT NULL CHECK (kind IN ('login_failed', 'mfa_failed', 'key_auth_failed_burst',
                                                    'session_revoked', 'staff_login', 'permission_denied')),
    actor_type text        NOT NULL CHECK (actor_type IN ('user', 'staff', 'system')),
    actor_id   uuid, -- null when nobody knows who it was
    org_id     uuid,
    ip         inet,
    detail     jsonb       NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(detail) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX ON security_events (kind, id DESC);
CREATE INDEX ON security_events (ip, id DESC);
CREATE INDEX ON security_events (org_id, id DESC) WHERE org_id IS NOT NULL;
CREATE INDEX ON security_events (actor_id, id DESC) WHERE actor_id IS NOT NULL;
CREATE INDEX ON security_events (created_at);

-- The only way in which bdrouter_app removes security events: rows older than 90 days (a
-- working default, OD-14), at most 10,000 in one call. Returns their number.
CREATE FUNCTION delete_expired_security_events() RETURNS integer LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    deleted integer;
BEGIN
    DELETE FROM public.security_events
     WHERE id IN (SELECT id FROM public.security_events
                   WHERE created_at < now() - interval '90 days' ORDER BY created_at LIMIT 10000);
    GET DIAGNOSTICS deleted = ROW_COUNT;
    RETURN deleted;
END $$;

REVOKE ALL ON FUNCTION delete_expired_security_events() FROM PUBLIC, bdrouter_app, bdrouter_ro;
GRANT EXECUTE ON FUNCTION delete_expired_security_events() TO bdrouter_app;

REVOKE ALL ON audit_logs, audit_chain, audit_head_exports, security_events FROM PUBLIC, bdrouter_app, bdrouter_ro;
GRANT SELECT, INSERT (id, actor_type, actor_id, org_id, action, target_type, target_id, ip, user_agent, before, after)
    ON audit_logs TO bdrouter_app;
GRANT SELECT, INSERT (seq, row_hash) ON audit_head_exports TO bdrouter_app;
GRANT SELECT, INSERT (id, kind, actor_type, actor_id, org_id, ip, detail) ON security_events TO bdrouter_app;
GRANT SELECT ON audit_logs, audit_head_exports, security_events TO bdrouter_ro;
