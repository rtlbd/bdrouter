package bifrostlint

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// topLevelKeys are the properties the v2.9.2 configuration schema
// (transports/config.schema.json at tag transports/v2.9.2) defines at the top
// level, where it allows no others.
var topLevelKeys = []string{
	"$schema", "access_profiles", "agents", "alerting", "audit_logs", "auth_config", "circuit_breaker_config",
	"client", "cluster_config", "config_store", "datasheet_overrides", "disable_onboarding", "encryption_key",
	"env_label", "feature_flags", "framework", "governance", "guardrails_config", "large_payload_optimization",
	"load_balancer_config", "logs_store", "mcp", "model_routers", "plugins", "providers", "proxy_config", "relays",
	"scim_config", "server", "setup_token", "skills_registry", "source_of_truth", "vector_store", "version", "warp",
	"webhooks", "websocket",
}

// compatFlags are the flags of client.compat at v2.9.2. An omitted flag
// defaults to true for all of them except convert_decision_to_responses.
var compatFlags = []string{
	"convert_text_to_chat", "convert_chat_to_responses", "should_drop_params", "should_convert_params",
	"azure_deepseek", "force_reasoning_only_models_to_responses", "convert_decision_to_responses",
}

// foldedNames are the substrings that make Bifrost's pricing lookup treat a
// provider as another, catalogued one.
var foldedNames = []string{
	"bedrock", "cohere", "together", "vertex_ai", "runwayml", "fireworks_ai", "github_copilot",
}

// placement maps a key to the only object that may contain it, for the message of
// rule 6. The profile lists each key there only.
var placement = map[string]string{
	"log_retention_days":          "client",
	"usage_estimation_tokenizers": "client",
	"pricing_url":                 "framework.pricing",
	"model_parameters_url":        "framework.pricing",
	"mcp_library_sync_interval":   "framework.pricing",
}

// emptySections are the sections of which BDRouter uses nothing. The file decides
// about a section only when the section is in it: what the management API stored in
// one that is absent stays in force after a restart. CT-21 shows both, for the
// sections of this list and for proxy_config.
var emptySections = []string{
	"governance.routing_rules", "governance.pricing_overrides", "governance.model_configs", "governance.providers",
	"governance.teams", "governance.customers", "governance.budgets", "governance.rate_limits",
	"plugins", "mcp.client_configs", "mcp.virtual_mcps", "model_routers", "agents", "relays", "webhooks",
	"datasheet_overrides",
}

// storeHonouringBases are the base types for which openai_config.disable_store
// has an effect at v2.9.2.
var storeHonouringBases = []string{"openai", "fireworks", "bedrock", "bedrock_mantle", "vertex"}

var (
	envReference = regexp.MustCompile(`^env\.[A-Za-z_][A-Za-z0-9_]*$`)

	// These patterns ignore case because the gateway does. They also cover fields
	// outside the profile, so that a credential is reported as one wherever it is.
	credentialKey = regexp.MustCompile(`(?i)(^|_)(password|passphrase|secret|token|credentials?|credentials_json|connection_string|private_key|key_pem|api_key|access_key|access_key_id|secret_key|encryption_key|authorization|admin_username)$`)
	keyValuePath  = regexp.MustCompile(`(?i)(^|\.)(keys|virtual_keys)\[\d+\]\.value$`)
	headerPath    = regexp.MustCompile(`(?i)(^|\.)(extra_headers|headers)\.[^.]+$`)

	// urlCredential finds user information or a query in a URL, with or without a
	// scheme. It works on the text, because a URL with a stray % or / in its password
	// does not parse.
	urlCredential = regexp.MustCompile(`(?s)(^|:)//.*[@?]|^[^/@:\s]+:[^@\s]*@`)
)

// passthroughClosed is rule 1. An omitted block on a built-in provider forwards
// every provider-native route. A custom provider forwards none by default; the
// block is required there as well so that the intent is visible and the rule has
// no exception.
func (c *checker) passthroughClosed() {
	c.eachProvider(func(path string, provider object) {
		routes, ok := lookup(provider, "passthrough.allowed_routes")
		if !ok || !isEmptyList(routes) {
			c.fail(1, path+".passthrough", `must be {"allowed_routes": []}`)
		}
	})
}

// credentialsAreReferences is rule 2. Only the string form of a reference passes:
// the gateway also reads a credential from an object such as {"value": "..."}, where
// it takes a literal as it is.
func (c *checker) credentialsAreReferences() {
	walk(c.root, "", func(path, key string, value any) {
		if s, ok := value.(string); ok && urlCredential.MatchString(s) {
			c.fail(2, path, "must not carry credentials or a query in a URL")
			return
		}
		if !credentialKey.MatchString(key) && !keyValuePath.MatchString(path) && !headerPath.MatchString(path) {
			return
		}
		if s, ok := value.(string); !ok || !envReference.MatchString(s) {
			c.fail(2, path, "holds a credential and must be an env.NAME reference")
		}
	})
}

// securitySwitches is rule 3.
func (c *checker) securitySwitches() {
	c.want(3, "version", float64(2))
	c.want(3, "source_of_truth", "config.json")
	c.want(3, "client.enforce_auth_on_inference", true)
	c.want(3, "client.allow_direct_keys", false)
	c.want(3, "governance.auth_config.is_enabled", true)
	for _, flag := range compatFlags {
		c.want(3, "client.compat."+flag, false)
	}
}

// explicitDecisions is rule 4.
func (c *checker) explicitDecisions() {
	// Zero is no decision: the gateway then keeps logs for ever, and uses its default size.
	for _, path := range []string{"client.log_retention_days", "client.max_request_body_size_mb"} {
		if v, _ := lookup(c.root, path); !positive(v) {
			c.fail(4, path, "must be set explicitly to a positive number")
		}
	}
	c.wantPresent(4, "client.vk_rotation_cooldown")
	c.wantPresent(4, "client.usage_estimation_tokenizers")

	const originsPath = "client.allowed_origins"
	value, _ := lookup(c.root, originsPath)
	origins, isList := value.([]any)
	if !isList {
		c.fail(4, originsPath, "must be an explicit list; when it is absent the gateway allows every origin")
	}
	for _, origin := range origins {
		if s, ok := origin.(string); !ok || strings.Contains(s, "*") {
			c.fail(4, originsPath, "must not contain a wildcard")
		}
	}

	c.eachProvider(func(path string, provider object) {
		if _, declared := provider["openai_config"]; !declared {
			return
		}
		if v, _ := lookup(provider, "openai_config.disable_store"); v != true {
			c.fail(4, path+".openai_config.disable_store", "must be true")
		}
	})
}

// customUpstreams is rule 5.
func (c *checker) customUpstreams() {
	c.eachProvider(func(path string, provider object) {
		if _, custom := provider["custom_provider_config"]; !custom {
			return
		}
		if provider["ignore_provider_cost"] != true {
			c.fail(5, path+".ignore_provider_cost", "must be true on a custom upstream")
		}
		for _, folded := range foldedNames {
			if strings.Contains(strings.ToLower(path), folded) {
				c.fail(5, path, "the name contains %q and would be priced as another provider", folded)
			}
		}
	})
}

// datasheetSettings is rule 6, except for unknown and misplaced keys, which
// onlyReviewedKeys reports.
func (c *checker) datasheetSettings() {
	c.wantPresent(6, "framework.pricing.pricing_url")
	c.wantPresent(6, "framework.pricing.model_parameters_url")
	c.want(6, "framework.pricing.mcp_library_sync_interval", float64(0))
}

// remainingProfile is rule 7: the file properties of the hardening profile that
// rules 1 to 6 do not name. onlyReviewedKeys adds to it that nothing else is
// configured.
func (c *checker) remainingProfile() {
	c.wantPresent(7, "setup_token")
	c.wantPresent(7, "encryption_key")
	for _, store := range []string{"config_store", "logs_store"} {
		c.want(7, store+".enabled", true)
		c.want(7, store+".type", "postgres")
	}
	c.want(7, "client.extra_fields_placement", "body")
	c.want(7, "client.enable_logging", true)
	c.want(7, "client.disable_content_logging", true)
	c.want(7, "client.allow_per_request_content_storage_override", false)
	c.want(7, "client.allow_per_request_raw_override", false)
	c.want(7, "feature_flags.flags.warp.enabled", false)
	c.want(7, "feature_flags.flags.phrase-suggestions.enabled", false)
	c.want(7, "proxy_config.enabled", false)
	for _, path := range emptySections {
		// null is refused too: the gateway reads it as absent.
		if list, ok := lookup(c.root, path); !ok || !isEmptyList(list) {
			c.fail(7, path, "must be the empty list []; without it, entries added through the management API survive a restart")
		}
	}
	c.wantPresent(7, "governance.auth_config.admin_username")
	c.wantPresent(7, "governance.auth_config.admin_password")

	for _, path := range []string{"framework.pricing.pricing_url", "framework.pricing.model_parameters_url"} {
		if v, ok := lookup(c.root, path); ok {
			if s, _ := v.(string); !strings.HasPrefix(s, "file:///") {
				c.fail(7, path, "must point at the pinned copy with a file:/// URL")
			}
		}
	}

	c.eachProvider(c.providerProfile)
	c.virtualKeys()
}

func (c *checker) providerProfile(path string, provider object) {
	if v, _ := lookup(provider, "network_config.max_retries"); v != float64(1) {
		c.fail(7, path+".network_config.max_retries", "must be 1")
	}
	for _, key := range []string{"default_request_timeout_in_seconds", "stream_idle_timeout_in_seconds"} {
		if v, _ := lookup(provider, "network_config."+key); !positive(v) {
			c.fail(7, path+".network_config."+key, "must be set explicitly to a positive number")
		}
	}
	for _, mode := range []string{"unary", "stream"} {
		if v, ok := lookup(provider, "on_client_disconnect."+mode); ok && v != "cancel" {
			c.fail(7, path+".on_client_disconnect."+mode, "must stay at \"cancel\"")
		}
	}

	// Without the block, the gateway allows every kind of request.
	if custom, ok := provider["custom_provider_config"].(object); ok && custom["allowed_requests"] == nil {
		c.fail(7, path+".custom_provider_config.allowed_requests", "must list the allowed kinds of request")
	}

	base := strings.TrimPrefix(path, "providers.")
	if v, ok := lookup(provider, "custom_provider_config.base_provider_type"); ok {
		base, _ = v.(string)
	}
	if _, declared := provider["openai_config"]; !declared && slices.Contains(storeHonouringBases, base) {
		c.fail(7, path+".openai_config", "must be declared: this provider honours disable_store")
	}
}

func (c *checker) virtualKeys() {
	const listPath = "governance.virtual_keys"
	keys := listAt(c.root, listPath)
	if len(keys) == 0 {
		c.fail(7, listPath, "must declare at least one gateway profile")
	}
	for i, item := range keys {
		path := fmt.Sprintf("%s[%d]", listPath, i)
		vk, _ := item.(object)
		for _, field := range []string{"id", "name", "value"} {
			if s, _ := vk[field].(string); s == "" {
				c.fail(7, path+"."+field, "must be set")
			}
		}
		configs := listAt(vk, "provider_configs")
		if len(configs) == 0 {
			c.fail(7, path+".provider_configs", "must list the allowed providers")
		}
		for j, item := range configs {
			config, _ := item.(object)
			for _, field := range []string{"allowed_models", "key_ids"} {
				if list := listAt(config, field); len(list) == 0 || !allExact(list) {
					c.fail(7, fmt.Sprintf("%s.provider_configs[%d].%s", path, j, field), "must list exact values")
				}
			}
		}
	}
}

func isEmptyList(v any) bool {
	list, ok := v.([]any)
	return ok && len(list) == 0
}

func positive(v any) bool {
	n, ok := v.(float64)
	return ok && n > 0
}

// allExact reports whether every entry of an allow-list names one value. The gateway
// takes "*" as every value and "regex:..." as a pattern.
func allExact(list []any) bool {
	return !slices.ContainsFunc(list, func(entry any) bool {
		s, _ := entry.(string)
		return s == "" || s == "*" || strings.HasPrefix(strings.ToLower(s), "regex:")
	})
}
