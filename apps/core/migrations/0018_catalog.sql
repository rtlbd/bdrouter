-- Staff manage the catalog. The rules about what may serve a customer are in the database, because
-- they must also hold for a second code path, a wrong query and two changes at the same time.
-- Design: docs/DATABASE_SCHEMA.md, section 4.4; docs/ARCHITECTURE.md, ADR-29.
--
-- Triggers check only what starts. Stopping is never refused. They read again after taking their
-- locks, so transactions have to be READ COMMITTED, which is the default.
--
-- The background jobs get a role of their own, bdrouter_worker. It has the rights of bdrouter_app and
-- those that this migration gives it: to store what probes and checks found, and what only the jobs
-- need. Whoever takes over a process that customers can reach must not be able to say that a route is
-- fit, nor to change a balance and then to hide it.
--
--   bdrouter_app     bdrouter edge and api
--   bdrouter_worker  bdrouter worker

-- The owner of the database may not create a role or give a membership.
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'bdrouter_worker' AND pg_has_role(oid, 'bdrouter_app', 'USAGE')) THEN
        RAISE EXCEPTION 'the role bdrouter_worker does not exist or is no member of bdrouter_app: the administrator of the server must first run the script that creates the roles (deploy/compose/postgres/init.sql)'
            USING ERRCODE = 'undefined_object';
    END IF;
END $$;

-- 1. Until now nothing probed a route: whatever the columns say was not written by a probe.
UPDATE model_routes SET status = 'disabled', last_probe_at = NULL, last_probe_status = NULL, last_probe_error = NULL, updated_at = now()
 WHERE last_probe_at IS NOT NULL OR last_probe_status IS NOT NULL OR last_probe_error IS NOT NULL;

ALTER TABLE model_routes ADD CONSTRAINT model_routes_probe_check
    CHECK ((last_probe_at IS NULL) = (last_probe_status IS NULL)
           AND (last_probe_status IS NULL OR last_probe_status IN ('passed', 'failed'))
           AND (last_probe_status IS NOT DISTINCT FROM 'failed') = (last_probe_error IS NOT NULL)
           AND last_probe_error ~ '^[a-z][a-z0-9_]{0,63}$'); -- a word of Core, never text of the gateway or the provider

-- The records of the gateway name the provider, so a cost must belong to one provider. Core sends
-- "provider/model" and the gateway splits at the first slash, so the name has none.
ALTER TABLE providers
    ADD CONSTRAINT providers_gateway_provider_name_key UNIQUE (gateway_provider_name),
    ADD CONSTRAINT providers_gateway_provider_name_check CHECK (gateway_provider_name ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    ADD CONSTRAINT providers_slug_check CHECK (slug ~ '^[a-z0-9][a-z0-9_-]{0,63}$');
-- Slugs are in public addresses and never change. One or two parts, each with single ".", "_" or "-" inside.
ALTER TABLE models ADD CONSTRAINT models_slug_check
    CHECK (length(slug) <= 128 AND slug ~ '^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)?$');
ALTER TABLE provider_models ADD CONSTRAINT provider_models_upstream_model_id_check
    CHECK (upstream_model_id COLLATE "C" ~ '^[!-~]{1,200}$');

-- An absent name means no. Core checks the values.
ALTER TABLE provider_models ADD CONSTRAINT provider_models_capabilities_check
    CHECK (jsonb_typeof(capabilities) = 'object' AND capabilities - ARRAY[
        'streaming', 'sampling', 'tools', 'forced_tool_choice', 'json_object', 'json_schema', 'vision', 'image_input_tokens',
        'reasoning_efforts', 'prompt_caching'] = '{}');

-- The spend alarm reads the last hour, every minute. Rows arrive in the order of this column.
CREATE INDEX usage_records_created_at_idx ON usage_records USING brin (created_at);

-- 2. Probes that staff request and the worker runs. At most one is open for a route.
CREATE TABLE route_probes (
    id           uuid        PRIMARY KEY,
    route_id     uuid        NOT NULL REFERENCES model_routes (id),
    requested_by uuid        NOT NULL REFERENCES staff_users (id),
    status       text        NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'passed', 'failed')),
    error        text, -- a word of Core
    attempt_id   uuid, -- the id of the upstream call
    locked_until timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    finished_at  timestamptz,
    CONSTRAINT route_probes_running_check
        CHECK (status <> 'running' OR (attempt_id IS NOT NULL AND locked_until IS NOT NULL)),
    CONSTRAINT route_probes_finished_check CHECK ((status IN ('passed', 'failed')) = (finished_at IS NOT NULL)),
    CONSTRAINT route_probes_error_check
        CHECK ((status = 'failed') = (error IS NOT NULL) AND error ~ '^[a-z][a-z0-9_]{0,63}$')
);
CREATE UNIQUE INDEX route_probes_open_key ON route_probes (route_id) WHERE status IN ('queued', 'running');
CREATE INDEX route_probes_created_at_idx ON route_probes (created_at);
CREATE INDEX route_probes_route_id_idx ON route_probes (route_id, created_at); -- the last probe of a route

-- 3. What the worker last saw of the gateway. The Admin API cannot reach the gateway and reads this.
CREATE TABLE gateway_observations (
    gateway_instance text        NOT NULL,
    part             text        NOT NULL CHECK (part IN ('liveness', 'canary', 'configuration', 'evidence')),
    subject          text        NOT NULL DEFAULT '', -- the profile of a canary, otherwise empty
    status           text        NOT NULL CHECK (status IN ('ok', 'failed', 'unknown')),
    reason           text        CHECK (reason ~ '^[a-z][a-z0-9_]{0,63}$'),
    detail           jsonb       NOT NULL DEFAULT '{}',
    checked_at       timestamptz NOT NULL,
    PRIMARY KEY (gateway_instance, part, subject),
    -- A number, and names of settings that differ. Never a value, and never text of the gateway.
    CONSTRAINT gateway_observations_detail_check
        CHECK (jsonb_typeof(detail) = 'object' AND detail - ARRAY['dropped_logs', 'differences'] = '{}'
               AND coalesce(jsonb_typeof(detail -> 'dropped_logs') = 'number', true)
               AND coalesce(jsonb_typeof(detail -> 'differences') = 'array', true)
               AND NOT jsonb_path_exists(detail,
                   'strict $.differences[*] ? (@.type() != "string" || !(@ like_regex "^[a-z][a-z0-9_.]{0,63}$"))', '{}', true))
);

-- 4. The activation rule, once. Both functions return words in a fixed order, and nothing when the
-- rule is met. The Admin API shows them, so there is no second version of the rule in Go.

-- What a route rests on. "starting" adds what is needed only to activate it.
CREATE FUNCTION route_unmet(wanted uuid, starting boolean) RETURNS text[]
    LANGUAGE sql STABLE SET search_path = pg_catalog, pg_temp AS $$
    SELECT array_remove(ARRAY[
        CASE WHEN p.status <> 'active' THEN 'provider_disabled' END,
        CASE WHEN pm.status = 'disabled' OR (starting AND pm.status <> 'active') THEN 'provider_model_disabled' END,
        CASE WHEN g.status <> 'active' OR g.purpose <> 'managed' THEN 'profile_disabled' END,
        CASE WHEN pm.modality <> m.modality THEN 'modality_differs' END,
        CASE WHEN pm.usage_reliability <> 'verified' THEN 'usage_not_verified' END,
        CASE WHEN NOT pm.cap_verified THEN 'cap_not_verified' END,
        -- What customers pay (cost_plus) and what BDRouter earns depend on the route. So a price counts for the
        -- routes that existed when it was requested: another provider model needs the price approved again. So
        -- does a provider price at which the route sells below cost: whoever agreed on the price before did not
        -- know it. What counts is the last price that two people approved, or the first one, as for the guard
        -- rail; a planned one only when none has begun. Without a price nothing is sold.
        CASE WHEN starting AND (
                 SELECT a.created_at < greatest(r.created_at, loss.known_at)
                   FROM public.model_price_versions v JOIN public.approval_requests a ON a.id = v.approval_request_id
                  WHERE v.model_id = r.model_id AND NOT isempty(tstzrange(v.effective_from, v.effective_to))
                  ORDER BY v.effective_from > now(), a.single_operator, CASE WHEN a.single_operator THEN v.effective_from END, v.effective_from DESC
                  LIMIT 1) THEN 'price_not_confirmed' END,
        CASE WHEN NOT starting THEN NULL
             WHEN r.last_probe_status IS NULL THEN 'route_not_probed'
             WHEN r.last_probe_status <> 'passed' THEN 'probe_failed'
             WHEN r.last_probe_at <= now() - interval '1 hour' THEN 'probe_outdated' END -- 1 hour: a working default
    ], NULL)
      FROM public.model_routes r
      JOIN public.models m ON m.id = r.model_id
      JOIN public.provider_models pm ON pm.id = r.provider_model_id
      JOIN public.providers p ON p.id = pm.provider_id
      JOIN public.gateway_profiles g ON g.id = r.gateway_profile_id
      -- When the last provider price came at which the route sells below cost, now or by a planned version: in
      -- a time that has not ended, one of the five amounts is above the list price with the spread. A mark-up
      -- and a spread are never negative, so only a fixed price can be too low. Package pricebook counts alike.
      LEFT JOIN LATERAL (
          SELECT max(c.created_at) AS known_at
            FROM public.provider_price_versions c
            JOIN public.model_price_versions l ON l.model_id = r.model_id AND l.pricing_mode = 'fixed'
             AND tstzrange(l.effective_from, l.effective_to) && tstzrange(c.effective_from, c.effective_to)
            JOIN public.fx_rates f ON f.base_currency = 'USD' AND f.quote_currency = 'BDT'
             AND tstzrange(f.effective_from, f.effective_to) && (tstzrange(l.effective_from, l.effective_to) * tstzrange(c.effective_from, c.effective_to))
           WHERE c.provider_model_id = r.provider_model_id
             AND least(c.effective_to, l.effective_to, f.effective_to) > now() IS NOT FALSE
             AND EXISTS (SELECT FROM (VALUES
                     (l.input_usd_per_mtok, c.input_usd_per_mtok),
                     (l.output_usd_per_mtok, c.output_usd_per_mtok),
                     (coalesce(l.cached_read_usd_per_mtok, l.input_usd_per_mtok), coalesce(c.cached_read_usd_per_mtok, c.input_usd_per_mtok)),
                     (coalesce(l.cached_write_usd_per_mtok, l.input_usd_per_mtok), coalesce(c.cached_write_usd_per_mtok, c.input_usd_per_mtok)),
                     (coalesce(l.per_request_usd, 0), coalesce(c.per_request_usd, 0))) AS a (list, cost)
                  WHERE a.list * (10000 + f.spread_bps) < a.cost * 10000)
      ) loss ON starting
     WHERE r.id = wanted
$$;

-- A model needs an active route that is fit and whose last check passed. The age of that check does
-- not matter here: the drift check repeats it for every active route.
CREATE FUNCTION model_unmet(wanted uuid) RETURNS text[]
    LANGUAGE sql STABLE SET search_path = pg_catalog, pg_temp AS $$
    SELECT coalesce(
        (SELECT public.route_unmet(r.id, false)
                || CASE WHEN r.last_probe_status IS DISTINCT FROM 'passed' THEN ARRAY['probe_failed'] ELSE '{}' END
           FROM public.model_routes r WHERE r.model_id = wanted AND r.status = 'active'),
        ARRAY['no_active_route'])
$$;

CREATE FUNCTION check_route_activation() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    unmet text[];
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.status = 'active' THEN
            RAISE EXCEPTION 'a new route is disabled'
                USING ERRCODE = 'check_violation', CONSTRAINT = 'model_routes_activation';
        END IF;
        RETURN NEW;
    END IF;
    IF (NEW.model_id, NEW.provider_model_id, NEW.gateway_profile_id)
       IS DISTINCT FROM (OLD.model_id, OLD.provider_model_id, OLD.gateway_profile_id) THEN
        RAISE EXCEPTION 'the target of a route does not change'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'model_routes_target_fixed';
    END IF;
    IF NEW.status <> 'active' OR OLD.status = 'active' THEN
        RETURN NEW;
    END IF;
    PERFORM FROM public.providers p JOIN public.provider_models pm ON pm.provider_id = p.id
      WHERE pm.id = NEW.provider_model_id FOR SHARE;
    PERFORM FROM public.gateway_profiles WHERE id = NEW.gateway_profile_id FOR SHARE;
    unmet := public.route_unmet(NEW.id, true); -- the stored row: a probe result does not come with an activation
    IF cardinality(unmet) > 0 THEN
        RAISE EXCEPTION 'the route is not activated: %', array_to_string(unmet, ', ')
            USING ERRCODE = 'check_violation', CONSTRAINT = 'model_routes_activation';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER activation BEFORE INSERT OR UPDATE ON model_routes FOR EACH ROW EXECUTE FUNCTION check_route_activation();

-- "deprecated" still serves, so a model gets there only from "active".
CREATE FUNCTION check_model_activation() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    unmet text[];
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.status IN ('active', 'deprecated') THEN
            RAISE EXCEPTION 'a new model is a draft'
                USING ERRCODE = 'check_violation', CONSTRAINT = 'models_activation';
        END IF;
        RETURN NEW;
    END IF;
    IF NEW.modality <> OLD.modality THEN
        RAISE EXCEPTION 'the modality of a model does not change'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'models_modality_fixed';
    END IF;
    IF NEW.status = OLD.status OR NEW.status IN ('draft', 'disabled') THEN
        RETURN NEW;
    END IF;
    IF NEW.status = 'deprecated' THEN
        IF OLD.status = 'active' THEN
            RETURN NEW;
        END IF;
        RAISE EXCEPTION 'only an active model becomes deprecated'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'models_activation';
    END IF;
    PERFORM FROM public.model_routes WHERE model_id = NEW.id AND status = 'active' FOR SHARE;
    unmet := public.model_unmet(NEW.id);
    IF cardinality(unmet) > 0 THEN
        RAISE EXCEPTION 'the model is not activated: %', array_to_string(unmet, ', ')
            USING ERRCODE = 'check_violation', CONSTRAINT = 'models_activation';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER activation BEFORE INSERT OR UPDATE ON models FOR EACH ROW EXECUTE FUNCTION check_model_activation();

-- 5. The verified flags say what was found with the values of that time. When a model may do more, or an
-- image counts less, nobody has checked its cap and its usage: the hold rests on both.
CREATE FUNCTION withdraw_verification() RETURNS trigger
    LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF NEW.modality <> OLD.modality
       OR coalesce(NEW.max_output_tokens, 0) > coalesce(OLD.max_output_tokens, 0)
       OR EXISTS (SELECT FROM jsonb_each(NEW.capabilities) AS wanted (name, value)
                   WHERE name <> 'prompt_caching' AND value = 'true' AND OLD.capabilities -> name IS DISTINCT FROM 'true')
       OR coalesce(NEW.capabilities -> 'image_input_tokens' < OLD.capabilities -> 'image_input_tokens', -- or it is new
                   NEW.capabilities ? 'image_input_tokens')
       OR NOT coalesce(NEW.capabilities -> 'reasoning_efforts', '[]') <@ coalesce(OLD.capabilities -> 'reasoning_efforts', '[]') THEN
        NEW.cap_verified := false;
        NEW.usage_reliability := 'unverified';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER verification BEFORE UPDATE ON provider_models FOR EACH ROW EXECUTE FUNCTION withdraw_verification();

-- 6. When something that a route rests on is withdrawn, the route stops with it.
CREATE FUNCTION stop_unfit_routes() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    UPDATE public.model_routes r SET status = 'disabled', updated_at = now()
     WHERE r.status = 'active' AND cardinality(public.route_unmet(r.id, false)) > 0
       AND CASE TG_TABLE_NAME
               WHEN 'providers' THEN r.provider_model_id IN (SELECT id FROM public.provider_models WHERE provider_id = NEW.id)
               WHEN 'provider_models' THEN r.provider_model_id = NEW.id
               ELSE r.gateway_profile_id = NEW.id
           END;
    RETURN NULL;
END $$;
CREATE TRIGGER stop_routes AFTER UPDATE OF status ON providers FOR EACH ROW EXECUTE FUNCTION stop_unfit_routes();
-- Without "OF": what the trigger "verification" changed does not count as named in the statement.
CREATE TRIGGER stop_routes AFTER UPDATE ON provider_models FOR EACH ROW
    WHEN ((NEW.status, NEW.usage_reliability, NEW.cap_verified, NEW.modality)
          IS DISTINCT FROM (OLD.status, OLD.usage_reliability, OLD.cap_verified, OLD.modality))
    EXECUTE FUNCTION stop_unfit_routes();
CREATE TRIGGER stop_routes AFTER UPDATE OF status, purpose ON gateway_profiles FOR EACH ROW EXECUTE FUNCTION stop_unfit_routes();

-- 7. What the processes of customers and the worker do to a route. None of these can start one.

-- The output cap of a provider model does not hold: a hold is then no upper bound of a charge. The one
-- rule for every such finding, whoever made it. All routes of the provider model stop, and their check
-- results are void, also of a probe that runs now. The way back is a person who verifies the cap again,
-- and a new probe. True when the cap was called verified, or a route served, until now; that also leaves
-- an audit row, with the role that found it: bdrouter_app is the edge, bdrouter_worker the worker.
-- Takes the place of disable_model_route of migration 0017, which a passed probe could undo.
DROP FUNCTION disable_model_route(uuid);
CREATE FUNCTION withdraw_output_cap(served uuid, finding text) RETURNS boolean
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp SET lock_timeout = '3s' AS $$
DECLARE
    verified boolean;
    stopped  uuid[];
BEGIN
    IF finding IS NULL OR finding NOT IN ('cap_not_enforced', 'output_above_cap') THEN
        RAISE EXCEPTION 'this finding says nothing about the output cap' USING ERRCODE = 'check_violation';
    END IF;
    SELECT cap_verified INTO verified FROM public.provider_models WHERE id = served FOR NO KEY UPDATE;
    -- Before the first change: the trigger on the provider model stops the routes as well.
    SELECT coalesce(array_agg(r.id) FILTER (WHERE r.status = 'active'), '{}') INTO stopped
      FROM (SELECT id, status FROM public.model_routes WHERE provider_model_id = served ORDER BY id FOR NO KEY UPDATE) r;
    -- Also when the cap was not verified: a person who read the model before this finding has to read it again.
    UPDATE public.provider_models SET cap_verified = false, updated_at = now() WHERE id = served;
    UPDATE public.model_routes
       SET status = 'disabled', last_probe_at = now(), last_probe_status = 'failed', last_probe_error = finding, updated_at = now()
     WHERE provider_model_id = served;
    UPDATE public.route_probes b SET status = 'failed', error = 'route_changed', finished_at = now(), locked_until = NULL
      FROM public.model_routes r
     WHERE b.route_id = r.id AND r.provider_model_id = served AND b.status IN ('queued', 'running');
    IF verified IS NOT TRUE AND cardinality(stopped) = 0 THEN
        RETURN false;
    END IF;
    INSERT INTO public.audit_logs (id, actor_type, action, target_type, target_id, after)
    VALUES (
        encode(set_bit(set_bit( -- a UUID of version 7, as in expire_approval_requests()
            overlay(uuid_send(gen_random_uuid())
                    PLACING substring(int8send((extract(epoch FROM clock_timestamp()) * 1000)::bigint) FROM 3) FROM 1 FOR 6),
            52, 1), 53, 1), 'hex')::uuid,
        'system', 'provider_model.cap_withdrawn', 'provider_model', served::text,
        jsonb_build_object('finding', finding, 'stopped_routes', to_jsonb(stopped),
            -- current_user is the owner of this function. Nobody can take a role that he is no member of.
            'found_by', CASE current_setting('role') WHEN 'none' THEN session_user ELSE current_setting('role') END));
    RETURN true;
END $$;

-- Ends a probe. Only the attempt that runs can do so. "failure" is null for a probe that passed, and "begun"
-- is the time of this database at which it began. False when the result does not count: the probe has ended
-- meanwhile, or the route has a result that was stored since then, as in record_route_check.
CREATE FUNCTION finish_route_probe(probe uuid, attempt uuid, begun timestamptz, failure text) RETURNS boolean
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    target   uuid;
    served   uuid;
    uncapped boolean := failure IS NOT NULL AND failure IN ('cap_not_enforced', 'output_above_cap');
    ended    boolean;
BEGIN
    SELECT r.id, r.provider_model_id INTO target, served
      FROM public.route_probes b JOIN public.model_routes r ON r.id = b.route_id WHERE b.id = probe AND b.attempt_id = attempt;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    -- The order of the locks, as everywhere: provider model, route, probe.
    IF uncapped THEN
        PERFORM FROM public.provider_models WHERE id = served FOR NO KEY UPDATE;
    END IF;
    PERFORM FROM public.model_routes WHERE id = target FOR NO KEY UPDATE;
    UPDATE public.route_probes
       SET status = CASE WHEN failure IS NULL THEN 'passed' ELSE 'failed' END, error = failure, finished_at = now(), locked_until = NULL
     WHERE id = probe AND status = 'running' AND attempt_id = attempt;
    ended := FOUND;
    IF uncapped THEN
        PERFORM public.withdraw_output_cap(served, failure); -- it holds whether or not the probe was still open
    ELSIF ended AND (failure IS NULL OR failure NOT IN ('worker_lost', 'gateway_unreachable')) THEN -- these say nothing about the route
        UPDATE public.model_routes
           SET last_probe_at = now(), last_probe_status = CASE WHEN failure IS NULL THEN 'passed' ELSE 'failed' END,
               last_probe_error = failure, updated_at = now()
         WHERE id = target AND (last_probe_at IS NULL OR last_probe_at < begun);
        RETURN FOUND;
    END IF;
    RETURN ended;
END $$;

-- Stores the result of a drift check and returns true, for a route that is still active. "begun" is the
-- time of this database at which the check began: a result that was stored since then is newer and stays. A
-- route that failed stays active, unless its output cap does not hold; that finding holds whatever its age.
CREATE FUNCTION record_route_check(wanted uuid, begun timestamptz, failure text) RETURNS boolean
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF failure IN ('cap_not_enforced', 'output_above_cap') THEN
        PERFORM public.withdraw_output_cap(provider_model_id, failure) FROM public.model_routes WHERE id = wanted;
        RETURN FOUND;
    END IF;
    IF failure IN ('worker_lost', 'gateway_unreachable') THEN
        RETURN false;
    END IF;
    UPDATE public.model_routes
       SET last_probe_at = now(), last_probe_status = CASE WHEN failure IS NULL THEN 'passed' ELSE 'failed' END,
           last_probe_error = failure, updated_at = now()
     WHERE id = wanted AND status = 'active' AND (last_probe_at IS NULL OR last_probe_at < begun);
    RETURN FOUND;
END $$;

-- 8. A finding of a customer process does not stand in the way of the same finding of the worker, and
-- such a process opens the one kind that it can see: an answer above the output cap. So nobody closes
-- the mouth of reconciliation by opening its findings first, where a person expects them.
ALTER TABLE reconciliation_items ADD COLUMN opened_by text NOT NULL DEFAULT current_user; -- nobody may write it
UPDATE reconciliation_items SET opened_by = CASE code WHEN 'usage_above_cap' THEN 'bdrouter_app' ELSE 'bdrouter_worker' END;
ALTER TABLE reconciliation_items ADD CONSTRAINT reconciliation_items_opened_by_check
    CHECK (opened_by <> 'bdrouter_app' OR (code = 'usage_above_cap' AND subject_type = 'inference_request' AND run_id IS NULL));
DROP INDEX reconciliation_items_open_key;
CREATE UNIQUE INDEX reconciliation_items_open_key ON reconciliation_items (code, subject_type, subject_id, opened_by)
    WHERE status = 'open';

-- 9. What migration 0017 says about bdrouter_app also holds for the worker: no credit, no other type.
-- check_actor() lets a role write only what it names, so the worker writes no row as anybody.
DROP TRIGGER poster ON ledger_transactions;
CREATE TRIGGER poster BEFORE INSERT ON ledger_transactions FOR EACH ROW
    WHEN (current_user IN ('bdrouter_app', 'bdrouter_worker') AND NEW.type <> 'usage_capture')
    EXECUTE FUNCTION refuse_ledger_type();

CREATE OR REPLACE FUNCTION check_wallet_balance_after() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    of_wallet boolean;
BEGIN
    SELECT kind = 'customer_wallet' INTO of_wallet FROM public.ledger_accounts WHERE id = NEW.account_id;
    IF of_wallet <> (NEW.wallet_balance_after_micros IS NOT NULL) THEN
        RAISE EXCEPTION 'ledger entry %: wallet_balance_after_micros belongs on entries of a customer wallet, and only there', NEW.id
            USING ERRCODE = 'check_violation';
    END IF;
    IF of_wallet AND NEW.direction = 'credit' AND current_user IN ('bdrouter_app', 'bdrouter_worker') THEN
        RAISE EXCEPTION 'ledger entry %: the role % may not credit a wallet', NEW.id, current_user
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END $$;

-- 10. Rights of the jobs that bdrouter_app had until now. It inserts outbox events, audit rows, usage
-- records and findings, and reads none of them.
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM bdrouter_worker;

REVOKE SELECT, UPDATE, DELETE ON outbox_events FROM bdrouter_app;
REVOKE ALL ON reconciliation_runs, ledger_balance_checkpoints, audit_head_exports, approval_requests FROM bdrouter_app;
REVOKE SELECT ON reconciliation_items, audit_logs, usage_records FROM bdrouter_app;
REVOKE DELETE ON sessions, email_tokens FROM bdrouter_app;
REVOKE UPDATE (last_used_at) ON api_keys FROM bdrouter_app;
REVOKE UPDATE (settle_attempts) ON inference_requests FROM bdrouter_app;

GRANT SELECT, DELETE, UPDATE (available_at, attempts, processed_at) ON outbox_events TO bdrouter_worker;
GRANT SELECT, INSERT (id, kind, window_start, window_end), UPDATE (status, summary, finished_at)
    ON reconciliation_runs TO bdrouter_worker;
GRANT SELECT, INSERT (account_id, as_of_entry_id, balance_micros, currency) ON ledger_balance_checkpoints TO bdrouter_worker;
GRANT SELECT, INSERT (seq, row_hash) ON audit_head_exports TO bdrouter_worker;
GRANT SELECT ON reconciliation_items, audit_logs, usage_records TO bdrouter_worker;
GRANT SELECT (id, kind, status) ON approval_requests TO bdrouter_worker;
GRANT DELETE ON sessions, email_tokens TO bdrouter_worker;
GRANT UPDATE (last_used_at) ON api_keys TO bdrouter_worker;
GRANT UPDATE (settle_attempts) ON inference_requests TO bdrouter_worker;

REVOKE ALL ON FUNCTION
    delete_expired_security_events(), expire_approval_requests(), delete_expired_staff_sessions(), delete_expired_idempotency_keys()
    FROM bdrouter_app;
-- A trigger function needs no right of whoever fires it.
REVOKE ALL ON FUNCTION
    require_approved_request(), keep_version_immutable(), check_ledger_balance(), reject_change(), set_created_xid(),
    require_own_ledger_transaction(), check_ledger_approval(), check_reservation_change(), check_wallet_balance_after(),
    keep_decided_request(), audit_row_hash(audit_logs), chain_audit_row(), check_actor(), refuse_ledger_type()
    FROM bdrouter_worker;
GRANT EXECUTE ON FUNCTION
    delete_expired_security_events(), expire_approval_requests(), delete_expired_staff_sessions(), delete_expired_idempotency_keys()
    TO bdrouter_worker;

-- 11. Rights on what is new, and of staff on the catalog.
REVOKE ALL ON route_probes, gateway_observations FROM PUBLIC, bdrouter_app, bdrouter_worker, bdrouter_staff, bdrouter_ro;
GRANT SELECT ON route_probes, gateway_observations TO bdrouter_worker, bdrouter_staff, bdrouter_ro;
-- To claim a probe. Neither its result nor its end.
GRANT UPDATE (status, attempt_id, locked_until) ON route_probes TO bdrouter_worker;
GRANT INSERT, UPDATE (status, reason, detail, checked_at) ON gateway_observations TO bdrouter_worker;

-- A column that is missing here has a value that the database chooses, or one that nobody changes: another
-- name in the gateway is another provider, about which nothing is verified and nothing is priced. Those
-- that no code uses yet (byok_supported, on_disconnect, cancel_billing, priority, weight) are among them.
GRANT SELECT ON providers, provider_models, models, gateway_profiles, model_routes TO bdrouter_staff;
GRANT INSERT (id, slug, display_name, gateway_provider_name, kind, status),
      UPDATE (display_name, status, updated_at)
    ON providers TO bdrouter_staff;
GRANT INSERT (id, provider_id, upstream_model_id, modality, context_window, max_output_tokens, default_output_cap, capabilities, status),
      UPDATE (modality, context_window, max_output_tokens, default_output_cap, capabilities, usage_reliability, cap_verified,
              status, updated_at)
    ON provider_models TO bdrouter_staff;
GRANT INSERT (id, slug, display_name, description, family, modality, visibility),
      UPDATE (display_name, description, family, status, visibility, updated_at)
    ON models TO bdrouter_staff;
GRANT INSERT (id, model_id, provider_model_id, gateway_profile_id),
      UPDATE (status, updated_at)
    ON model_routes TO bdrouter_staff;
GRANT INSERT (id, route_id, requested_by) ON route_probes TO bdrouter_staff;

REVOKE ALL ON FUNCTION
    route_unmet(uuid, boolean), model_unmet(uuid), check_route_activation(), check_model_activation(), withdraw_verification(),
    stop_unfit_routes(), withdraw_output_cap(uuid, text), finish_route_probe(uuid, uuid, timestamptz, text), record_route_check(uuid, timestamptz, text)
    FROM PUBLIC, bdrouter_app, bdrouter_worker, bdrouter_staff, bdrouter_ro;
GRANT EXECUTE ON FUNCTION withdraw_output_cap(uuid, text) TO bdrouter_app; -- and so to the worker
GRANT EXECUTE ON FUNCTION finish_route_probe(uuid, uuid, timestamptz, text), record_route_check(uuid, timestamptz, text) TO bdrouter_worker;
GRANT EXECUTE ON FUNCTION route_unmet(uuid, boolean), model_unmet(uuid) TO bdrouter_staff;
