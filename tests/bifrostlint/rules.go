package bifrostlint

import (
	"fmt"
	"net/url"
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

// placement maps a key to the only object that may contain it.
var placement = map[string]string{
	"log_retention_days":          "client",
	"usage_estimation_tokenizers": "client",
	"pricing_url":                 "framework.pricing",
	"model_parameters_url":        "framework.pricing",
	"mcp_library_sync_interval":   "framework.pricing",
}

// storeHonouringBases are the base types for which openai_config.disable_store
// has an effect at v2.9.2.
var storeHonouringBases = []string{"openai", "fireworks", "bedrock", "bedrock_mantle", "vertex"}

// unusedSections are gateway features the profile leaves unconfigured, plus
// the deprecated location of the admin credential.
var unusedSections = []string{
	"agents", "auth_config", "mcp", "relays", "vector_store", "webhooks", "websocket",
}

var (
	envReference = regexp.MustCompile(`^env\.[A-Za-z_][A-Za-z0-9_]*$`)

	credentialKey = regexp.MustCompile(`(?i)(^|_)(password|passphrase|secret|token|credentials?|private_key|api_key|access_key|secret_key|encryption_key|authorization|admin_username)$`)
	keyValuePath  = regexp.MustCompile(`(^|\.)(keys|virtual_keys)\[\d+\]\.value$`)
	headerPath    = regexp.MustCompile(`(^|\.)(extra_headers|headers)\.[^.]+$`)
)

// passthroughClosed is rule 1. An omitted block on a built-in provider forwards
// every provider-native route. A custom provider forwards none by default; the
// block is required there as well so that the intent is visible and the rule has
// no exception.
func (c *checker) passthroughClosed() {
	c.eachProvider(func(path string, provider object) {
		routes, ok := lookup(provider, "passthrough.allowed_routes")
		list, isList := routes.([]any)
		if !ok || !isList || len(list) != 0 {
			c.fail(1, path+".passthrough", `must be {"allowed_routes": []}`)
		}
	})
}

// credentialsAreReferences is rule 2.
func (c *checker) credentialsAreReferences() {
	walk(c.root, "", func(path, key string, value any) {
		if s, ok := value.(string); ok {
			if u, err := url.Parse(s); err == nil && u.User != nil {
				c.fail(2, path, "must not carry credentials in a URL")
				return
			}
		}
		if !credentialKey.MatchString(key) && !keyValuePath.MatchString(path) && !headerPath.MatchString(path) {
			return
		}
		switch v := value.(type) {
		case object, []any:
			// Containers are checked through their members.
		case string:
			if !envReference.MatchString(v) {
				c.fail(2, path, "holds a credential and must be an env.NAME reference")
			}
		default:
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
	c.wantPresent(4, "client.log_retention_days")
	c.wantPresent(4, "client.max_request_body_size_mb")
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

// keyPlacement is rule 6.
func (c *checker) keyPlacement() {
	for _, key := range sortedKeys(c.root) {
		_, misplaced := placement[key] // reported below, with the right place
		if !misplaced && !slices.Contains(topLevelKeys, key) {
			c.fail(6, key, "is not a top-level key of the v2.9.2 configuration schema")
		}
	}
	walk(c.root, "", func(path, key string, _ any) {
		if parent, restricted := placement[key]; restricted && path != parent+"."+key {
			c.fail(6, path, "belongs under %s", parent)
		}
	})
	c.wantPresent(6, "framework.pricing.pricing_url")
	c.wantPresent(6, "framework.pricing.model_parameters_url")
	c.want(6, "framework.pricing.mcp_library_sync_interval", float64(0))
}

// remainingProfile is rule 7: the file properties of the hardening profile that
// rules 1 to 6 do not name.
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
	c.wantPresent(7, "governance.auth_config.admin_username")
	c.wantPresent(7, "governance.auth_config.admin_password")

	for _, path := range []string{"framework.pricing.pricing_url", "framework.pricing.model_parameters_url"} {
		if v, ok := lookup(c.root, path); ok {
			if s, _ := v.(string); !strings.HasPrefix(s, "file:///") {
				c.fail(7, path, "must point at the pinned copy with a file:/// URL")
			}
		}
	}
	for _, section := range unusedSections {
		if _, present := c.root[section]; present {
			c.fail(7, section, "is not part of the profile and must not be configured")
		}
	}
	for i, plugin := range listAt(c.root, "plugins") {
		if p, _ := plugin.(object); p["name"] == "semantic_cache" {
			c.fail(7, fmt.Sprintf("plugins[%d]", i), "the semantic cache must not be configured")
		}
	}
	if len(listAt(c.root, "client.whitelisted_routes")) > 0 {
		c.fail(7, "client.whitelisted_routes", "must not exempt any route from authentication")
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
		if v, ok := vk["allow_all_providers"]; ok && v != false {
			c.fail(7, path+".allow_all_providers", "must not be enabled")
		}
		if v, ok := vk["disable_content_logging"]; ok && v != true {
			c.fail(7, path+".disable_content_logging", "must not switch content logging back on")
		}
		configs := listAt(vk, "provider_configs")
		if len(configs) == 0 {
			c.fail(7, path+".provider_configs", "must list the allowed providers")
		}
		for j, item := range configs {
			config, _ := item.(object)
			for _, field := range []string{"allowed_models", "key_ids"} {
				if list := listAt(config, field); len(list) == 0 || slices.Contains(list, any("*")) {
					c.fail(7, fmt.Sprintf("%s.provider_configs[%d].%s", path, j, field), "must list exact values")
				}
			}
		}
	}
}

func positive(v any) bool {
	n, ok := v.(float64)
	return ok && n > 0
}
