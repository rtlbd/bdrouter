-- What BDRouter sells, what it buys, and how the first is served by the second.
-- Design: docs/DATABASE_SCHEMA.md, section 4.4.

CREATE TABLE providers (
    id                    uuid        PRIMARY KEY,
    slug                  text        NOT NULL UNIQUE,
    display_name          text        NOT NULL,
    gateway_provider_name text        NOT NULL,
    kind                  text        NOT NULL CHECK (kind IN ('builtin', 'custom')),
    status                text        NOT NULL CHECK (status IN ('active', 'disabled')),
    byok_supported        boolean     NOT NULL DEFAULT false,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT providers_byok_check CHECK (NOT byok_supported OR kind = 'builtin')
);

CREATE TABLE provider_models (
    id                 uuid        PRIMARY KEY,
    provider_id        uuid        NOT NULL REFERENCES providers (id),
    upstream_model_id  text        NOT NULL,
    modality           text        NOT NULL CHECK (modality IN ('chat', 'embedding')),
    context_window     integer,
    max_output_tokens  integer,
    default_output_cap integer,
    capabilities       jsonb       NOT NULL DEFAULT '{}',
    usage_reliability  text        NOT NULL DEFAULT 'unverified' CHECK (usage_reliability IN ('verified', 'unverified')),
    cap_verified       boolean     NOT NULL DEFAULT false,
    on_disconnect      text        NOT NULL DEFAULT 'drain' CHECK (on_disconnect IN ('drain', 'cancel')),
    cancel_billing     text        NOT NULL DEFAULT 'unknown'
                                   CHECK (cancel_billing IN ('full', 'partial', 'none', 'unknown')),
    status             text        NOT NULL CHECK (status IN ('active', 'disabled', 'deprecated')),
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    UNIQUE (provider_id, upstream_model_id),
    -- A stream may be cancelled only when the provider is known not to bill it in full (ADR-16).
    CONSTRAINT provider_models_cancel_check
        CHECK (on_disconnect = 'drain' OR cancel_billing IN ('partial', 'none')),
    CONSTRAINT provider_models_chat_cap_check
        CHECK (modality <> 'chat' OR (max_output_tokens IS NOT NULL AND default_output_cap IS NOT NULL)),
    CONSTRAINT provider_models_default_cap_check CHECK (default_output_cap <= max_output_tokens)
);

-- An active model needs an active, probed route to a verified provider model. Core checks
-- that when it activates a model (Phase 4).
CREATE TABLE models (
    id           uuid        PRIMARY KEY,
    slug         text        NOT NULL UNIQUE,
    display_name text        NOT NULL,
    description  text,
    family       text,
    modality     text        NOT NULL CHECK (modality IN ('chat', 'embedding')),
    status       text        NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'active', 'deprecated', 'disabled')),
    visibility   text        NOT NULL DEFAULT 'private' CHECK (visibility IN ('public', 'private')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE gateway_profiles (
    id               uuid        PRIMARY KEY,
    name             text        NOT NULL UNIQUE,
    purpose          text        NOT NULL CHECK (purpose IN ('managed', 'byok')),
    gateway_instance text        NOT NULL,
    credential_ref   text        NOT NULL, -- the name of the secret, never its value
    status           text        NOT NULL CHECK (status IN ('active', 'disabled')),
    created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE model_routes (
    id                 uuid        PRIMARY KEY,
    model_id           uuid        NOT NULL REFERENCES models (id),
    provider_model_id  uuid        NOT NULL REFERENCES provider_models (id),
    gateway_profile_id uuid        NOT NULL REFERENCES gateway_profiles (id),
    priority           integer     NOT NULL DEFAULT 0,
    weight             integer     NOT NULL DEFAULT 1,
    status             text        NOT NULL DEFAULT 'disabled' CHECK (status IN ('active', 'disabled')),
    last_probe_at      timestamptz,
    last_probe_status  text, -- the value list is fixed with route probes in Phase 4
    last_probe_error   text,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT model_routes_probed_check CHECK (status <> 'active' OR last_probe_at IS NOT NULL)
);

-- At most one active route per model. Requests also resolve their route through this index.
CREATE UNIQUE INDEX model_routes_active_model_id_key ON model_routes (model_id) WHERE status = 'active';

REVOKE ALL ON providers, provider_models, models, gateway_profiles, model_routes
    FROM PUBLIC, bdrouter_app, bdrouter_ro;
GRANT SELECT, INSERT, UPDATE, DELETE ON providers, provider_models, models, gateway_profiles, model_routes
    TO bdrouter_app;
GRANT SELECT ON providers, provider_models, models, gateway_profiles, model_routes TO bdrouter_ro;

INSERT INTO gateway_profiles (id, name, purpose, gateway_instance, credential_ref, status)
VALUES ('01a2ce8b-d400-7000-8000-000000000001', 'managed-default', 'managed', 'default',
        'GATEWAY_PROFILE_KEY_MANAGED_DEFAULT', 'active');
