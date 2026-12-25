-- The processes of staff get a database role of their own, bdrouter_staff, and bdrouter_app loses
-- what only they need. Whoever takes over a process that customers can reach must not be able to make
-- a staff user, approve a request, raise a limit or change a price.
-- Design: docs/DATABASE_SCHEMA.md, section 2; docs/SECURITY.md, section 9.1.
--
--   bdrouter_app    bdrouter edge, api and worker
--   bdrouter_staff  bdrouter admin and bdrouter staff
--
-- From here on a migration that makes a table or a function states the rights of both, and of
-- bdrouter_ro: it first removes whatever default privileges may have given.

-- The owner of the database may not create a role. Without this check the first GRANT would fail with
-- a message that does not say what to do. Nothing of the migration stays.
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'bdrouter_staff') THEN
        RAISE EXCEPTION 'the role bdrouter_staff does not exist: the administrator of the server must first run the script that creates the roles (deploy/compose/postgres/init.sql)'
            USING ERRCODE = 'undefined_object';
    END IF;
END $$;

-- 1. bdrouter_staff: what the statements of the Admin API and of the operator commands need. It sees
-- no password hash, no TOTP secret and no hash of a token, a code or a key of a customer, and it
-- moves no money.

REVOKE ALL ON ALL TABLES IN SCHEMA public FROM bdrouter_staff;

GRANT SELECT, INSERT,
      UPDATE (password_hash, role, status, totp_secret_encrypted, totp_confirmed_at, last_used_step, failed_codes,
              last_login_at, access_changed_by, access_changed_at, updated_at)
    ON staff_users TO bdrouter_staff;
GRANT SELECT, INSERT, UPDATE (token_hash, mfa_verified_at, last_seen_at, revoked_at) ON staff_sessions TO bdrouter_staff;
GRANT SELECT, INSERT, UPDATE (used_at), DELETE ON staff_recovery_codes TO bdrouter_staff;

-- A request is made undecided; only an UPDATE decides it.
GRANT SELECT,
      INSERT (id, kind, subject_type, subject_id, payload, amount_micros, currency, reason, requested_by),
      UPDATE (status, decided_by, decided_at, single_operator)
    ON approval_requests TO bdrouter_staff;

GRANT SELECT, UPDATE (status, updated_at) ON organizations TO bdrouter_staff;
GRANT SELECT, INSERT, UPDATE (rpm_limit, tpm_limit, max_concurrent_requests, updated_by, updated_at) ON org_limits TO bdrouter_staff;
GRANT SELECT ON organization_members TO bdrouter_staff;
GRANT SELECT (id, email, email_verified_at, display_name, status, last_login_at, created_at),
      UPDATE (status, updated_at)
    ON users TO bdrouter_staff;
GRANT SELECT (user_id, confirmed_at) ON user_mfa_factors TO bdrouter_staff;
-- The sessions of a user who is disabled end.
GRANT SELECT (user_id, revoked_at), UPDATE (revoked_at) ON sessions TO bdrouter_staff;
GRANT SELECT (id, org_id) ON api_keys TO bdrouter_staff;

GRANT SELECT ON wallets, ledger_accounts, ledger_transactions, ledger_entries, inference_requests, usage_records TO bdrouter_staff;
GRANT SELECT (wallet_id, status, amount_micros) ON wallet_reservations TO bdrouter_staff;
GRANT SELECT (id, slug) ON models TO bdrouter_staff;
GRANT SELECT (id, rate) ON fx_rates TO bdrouter_staff;
GRANT SELECT ON system_settings TO bdrouter_staff;

GRANT SELECT, INSERT, DELETE,
      UPDATE (state, resource_type, resource_id, response_status, response_body, locked_until)
    ON idempotency_keys TO bdrouter_staff;
GRANT SELECT, INSERT (id, actor_type, actor_id, org_id, action, target_type, target_id, ip, user_agent, before, after)
    ON audit_logs TO bdrouter_staff;
GRANT INSERT (id, kind, actor_type, actor_id, org_id, ip, detail) ON security_events TO bdrouter_staff;

-- 2. bdrouter_app: the tables of staff are gone, and what staff decide can only be read.

REVOKE ALL ON staff_users, staff_sessions, staff_recovery_codes, approval_requests, org_limits, organizations,
              providers, provider_models, models, gateway_profiles, model_routes,
              provider_price_versions, model_price_versions, fx_rates
    FROM bdrouter_app;

-- For reconciliation (I9).
GRANT SELECT (id, kind, status) ON approval_requests TO bdrouter_app;
GRANT SELECT ON org_limits, providers, provider_models, models, gateway_profiles, model_routes,
                provider_price_versions, model_price_versions, fx_rates
    TO bdrouter_app;
-- A customer makes an organization and edits its profile. Its status is a decision of staff.
GRANT SELECT, INSERT (id, name, slug), UPDATE (name, country, billing_email, updated_at) ON organizations TO bdrouter_app;
-- So is the status of a user.
REVOKE INSERT, UPDATE (status) ON users FROM bdrouter_app;
GRANT INSERT (id, email, password_hash, display_name) ON users TO bdrouter_app;
-- The events of staff are among them, and no process of BDRouter reads the table.
REVOKE SELECT ON security_events FROM bdrouter_app;

-- 3. What the worker and the edge still have to do on those tables. Each function has the rights of
-- the owner and does one thing. Those of the worker take no argument: the period and the size of a
-- batch are not the choice of the caller.

-- Ends the pending requests that are older than their lifetime, at most 1000, each with its audit row,
-- and returns their number. It can give a request no other end. The rows are locked before the end of
-- the audit chain, as in every other transaction; a request that somebody decides now is skipped.
CREATE FUNCTION expire_approval_requests() RETURNS integer LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp SET lock_timeout = '3s' AS $$
DECLARE
    lifetime interval;
    request  public.approval_requests;
    expired  integer := 0;
BEGIN
    SELECT make_interval(hours => (value #>> '{}')::integer) INTO STRICT lifetime
      FROM public.system_settings WHERE key = 'approval_lifetime_hours';
    FOR request IN
        UPDATE public.approval_requests SET status = 'expired', decided_at = now()
         WHERE id IN (SELECT id FROM public.approval_requests
                       WHERE status = 'pending' AND created_at <= now() - lifetime
                       ORDER BY created_at LIMIT 1000 FOR UPDATE SKIP LOCKED)
        RETURNING *
    LOOP
        INSERT INTO public.audit_logs (id, actor_type, org_id, action, target_type, target_id, after)
        VALUES (
            -- A UUID of version 7, which this version of PostgreSQL does not make itself: the time in
            -- milliseconds in the first 6 bytes, and the version in place of that of a random UUID.
            encode(set_bit(set_bit(
                overlay(uuid_send(gen_random_uuid())
                        PLACING substring(int8send((extract(epoch FROM clock_timestamp()) * 1000)::bigint) FROM 3) FROM 1 FOR 6),
                52, 1), 53, 1), 'hex')::uuid,
            'system', CASE request.subject_type WHEN 'organization' THEN request.subject_id END,
            'approval_request.expired', 'approval_request', request.id::text, jsonb_build_object('kind', request.kind));
        expired := expired + 1;
    END LOOP;
    RETURN expired;
END $$;

-- Deletes sessions of staff that ended more than 30 days ago (a working default, OD-14), at most 1000.
CREATE FUNCTION delete_expired_staff_sessions() RETURNS integer LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    deleted integer;
BEGIN
    DELETE FROM public.staff_sessions
     WHERE id IN (SELECT id FROM public.staff_sessions
                   WHERE least(revoked_at, expires_at) < now() - interval '30 days' LIMIT 1000 FOR UPDATE SKIP LOCKED);
    GET DIAGNOSTICS deleted = ROW_COUNT;
    RETURN deleted;
END $$;

-- Deletes the idempotency keys of customers and staff that have expired, at most 1000.
CREATE FUNCTION delete_expired_idempotency_keys() RETURNS integer LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    deleted integer;
BEGIN
    DELETE FROM public.idempotency_keys
     WHERE (scope, key) IN (SELECT scope, key FROM public.idempotency_keys
                             WHERE expires_at <= now() ORDER BY expires_at LIMIT 1000 FOR UPDATE SKIP LOCKED);
    GET DIAGNOSTICS deleted = ROW_COUNT;
    RETURN deleted;
END $$;

-- Takes a route out of service, when the gateway did not enforce the output cap of a request on it.
-- The caller names the route, because only the edge sees the answer of the gateway. There is no way
-- back through this function: staff enable the route again.
CREATE FUNCTION disable_model_route(route uuid) RETURNS void LANGUAGE sql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp AS $$
    UPDATE public.model_routes SET status = 'disabled', updated_at = now() WHERE id = route AND status = 'active'
$$;

-- 4. Who may claim to be whom. A process of customers acts for users, one of staff for staff users and,
-- on the command line, for the system. Only the functions above act for the system in the worker: they
-- run as the owner of the table, who may write any actor.
CREATE FUNCTION check_actor() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    allowed boolean := CASE current_user
        WHEN 'bdrouter_app' THEN NEW.actor_type = 'user'
        WHEN 'bdrouter_staff' THEN NEW.actor_type IN ('staff', 'system')
        ELSE pg_has_role(current_user, (SELECT relowner FROM pg_class WHERE oid = TG_RELID), 'USAGE')
    END;
BEGIN
    IF allowed THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION '%: the role % may not write a row of the actor type %', TG_TABLE_NAME, current_user, NEW.actor_type
        USING ERRCODE = 'insufficient_privilege';
END $$;

-- The name comes before "chain", and triggers fire in the order of their names: a refused row does not
-- wait for the end of the chain, and nobody waits for it. The one exception is the row about the TOTP
-- secrets of customers, which "bdrouter staff rotate-totp-keys" seals again with the role of customers.
CREATE TRIGGER actor BEFORE INSERT ON audit_logs FOR EACH ROW
    WHEN ((current_user = 'bdrouter_app' AND NEW.actor_type = 'system' AND NEW.action = 'secrets.totp_keys_rotated'
           AND NEW.target_type = 'secrets' AND NEW.after ->> 'surface' = 'customers'
           AND num_nonnulls(NEW.org_id, NEW.target_id, NEW.before) = 0) IS NOT TRUE)
    EXECUTE FUNCTION check_actor();
CREATE TRIGGER actor BEFORE INSERT ON security_events FOR EACH ROW EXECUTE FUNCTION check_actor();

-- The function of 0014, which now refuses an id that exists. With "ON CONFLICT DO NOTHING" the row
-- would be left out after the end of the chain had moved, and the chain would be broken for good. The
-- lock on the end of the chain lets nobody else add a row between this look and the insert.
CREATE OR REPLACE FUNCTION chain_audit_row() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    SELECT seq + 1, row_hash INTO STRICT NEW.seq, NEW.prev_hash FROM public.audit_chain FOR UPDATE;
    IF EXISTS (SELECT FROM public.audit_logs WHERE id = NEW.id) THEN
        RAISE EXCEPTION 'the audit row % exists already', NEW.id USING ERRCODE = 'unique_violation';
    END IF;
    NEW.created_at := clock_timestamp();
    NEW.row_hash := public.audit_row_hash(NEW);
    UPDATE public.audit_chain SET seq = NEW.seq, row_hash = NEW.row_hash;
    RETURN NEW;
END $$;

-- 5. The two APIs share the table of idempotency keys, and each sees its own rows only. The scope
-- begins with the principal, "staff:<id>" for a staff user. The owner is not subject to the policies.
ALTER TABLE idempotency_keys ENABLE ROW LEVEL SECURITY;
CREATE POLICY customers ON idempotency_keys TO bdrouter_app USING (NOT starts_with(scope, 'staff:'));
CREATE POLICY staff ON idempotency_keys TO bdrouter_staff USING (starts_with(scope, 'staff:'));
CREATE POLICY read_only ON idempotency_keys FOR SELECT TO bdrouter_ro USING (true);

-- 6. The processes of customers post one type of ledger transaction, what a request cost, and it takes
-- money out of a wallet. A credit of any type, the use of an approval and the name of a staff user are
-- not theirs. The migration that brings the first credit without staff, a payment, extends this.
REVOKE INSERT ON ledger_transactions, reconciliation_items FROM bdrouter_app;
GRANT INSERT (id, type, idempotency_key, org_id, reference_type, reference_id) ON ledger_transactions TO bdrouter_app;
GRANT INSERT (id, run_id, code, subject_type, subject_id, expected, observed, delta_micros, currency, severity)
    ON reconciliation_items TO bdrouter_app;

CREATE FUNCTION refuse_ledger_type() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    RAISE EXCEPTION 'the role % may only post a usage_capture, not a %', current_user, NEW.type
        USING ERRCODE = 'insufficient_privilege';
END $$;
CREATE TRIGGER poster BEFORE INSERT ON ledger_transactions FOR EACH ROW
    WHEN (current_user = 'bdrouter_app' AND NEW.type <> 'usage_capture') EXECUTE FUNCTION refuse_ledger_type();

-- The function of 0009, which now also refuses a credit of a wallet by that role.
CREATE OR REPLACE FUNCTION check_wallet_balance_after() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    of_wallet boolean;
BEGIN
    SELECT kind = 'customer_wallet' INTO of_wallet FROM public.ledger_accounts WHERE id = NEW.account_id;
    IF of_wallet <> (NEW.wallet_balance_after_micros IS NOT NULL) THEN
        RAISE EXCEPTION 'ledger entry %: wallet_balance_after_micros belongs on entries of a customer wallet, and only there', NEW.id
            USING ERRCODE = 'check_violation';
    END IF;
    IF of_wallet AND NEW.direction = 'credit' AND current_user = 'bdrouter_app' THEN
        RAISE EXCEPTION 'ledger entry %: the role % may not credit a wallet', NEW.id, current_user
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END $$;

-- 7. Functions. A trigger function needs no right of whoever fires it.
REVOKE ALL ON FUNCTION
    require_approved_request(), keep_version_immutable(), check_ledger_balance(), reject_change(), set_created_xid(),
    require_own_ledger_transaction(), check_ledger_approval(), check_reservation_change(), check_wallet_balance_after(),
    keep_decided_request(), audit_row_hash(audit_logs), chain_audit_row(), delete_expired_security_events(),
    expire_approval_requests(), delete_expired_staff_sessions(), delete_expired_idempotency_keys(),
    disable_model_route(uuid), check_actor(), refuse_ledger_type()
    FROM PUBLIC, bdrouter_app, bdrouter_staff, bdrouter_ro;
GRANT EXECUTE ON FUNCTION
    delete_expired_security_events(), expire_approval_requests(), delete_expired_staff_sessions(),
    delete_expired_idempotency_keys(), disable_model_route(uuid)
    TO bdrouter_app;
