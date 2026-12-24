package bifrostlint

import (
	"regexp"
	"slices"
	"strconv"
)

// plain is the shape of a value that is no object: a scalar or a list of scalars.
type plain struct{}

// named is the shape of an object whose keys are provider names. Its member is the
// shape of each value.
type named struct{ member any }

// empty is the shape of a list that must be there without entries. The check is
// emptySections in the rules.
type empty struct{}

// profile lists every key the reviewed configuration uses, level by level: an
// object for an object, a list with one shape for a list of objects, plain{} for a
// setting, and empty{} for a section of which BDRouter uses nothing. Everything else
// fails, whatever its value: a feature nobody reviewed, a misspelled key, which the
// gateway ignores, and a key in another letter case, which the gateway obeys. When
// some values of a new key are unsafe, add a check of the value to the rules
// together with the key.
var profile = object{
	"$schema":         plain{},
	"version":         plain{},
	"source_of_truth": plain{},
	"setup_token":     plain{},
	"encryption_key":  plain{},
	"config_store":    store,
	"logs_store":      store,
	"client": object{
		"enforce_auth_on_inference":                  plain{},
		"allow_direct_keys":                          plain{},
		"extra_fields_placement":                     plain{},
		"drop_excess_requests":                       plain{},
		"enable_logging":                             plain{},
		"disable_content_logging":                    plain{},
		"allow_per_request_content_storage_override": plain{},
		"allow_per_request_raw_override":             plain{},
		"allowed_origins":                            plain{},
		"max_request_body_size_mb":                   plain{},
		"vk_rotation_cooldown":                       plain{},
		"usage_estimation_tokenizers":                plain{},
		"log_retention_days":                         plain{},
		"compat":                                     settings(compatFlags...),
	},
	"feature_flags": object{
		"flags": object{"warp": settings("enabled"), "phrase-suggestions": settings("enabled")},
	},
	"framework": object{
		"pricing": settings("pricing_url", "model_parameters_url", "mcp_library_sync_interval"),
	},
	"governance": object{
		"auth_config": settings("admin_username", "admin_password", "is_enabled"),
		"virtual_keys": []any{object{
			"id":          plain{},
			"name":        plain{},
			"description": plain{},
			"value":       plain{},
			"is_active":   plain{},
			"provider_configs": []any{
				settings("provider", "allowed_models", "key_ids"),
			},
		}},
		"routing_rules":     empty{},
		"pricing_overrides": empty{},
		"model_configs":     empty{},
		"providers":         empty{},
		"teams":             empty{},
		"customers":         empty{},
		"budgets":           empty{},
		"rate_limits":       empty{},
	},
	"plugins":             []any{settings("name", "enabled")},
	"mcp":                 object{"client_configs": empty{}, "virtual_mcps": empty{}},
	"model_routers":       empty{},
	"agents":              empty{},
	"relays":              empty{},
	"webhooks":            empty{},
	"datasheet_overrides": empty{},
	"proxy_config":        settings("enabled"),
	"providers": named{object{
		"keys": []any{
			settings("id", "name", "value", "models", "weight"),
		},
		"network_config": settings(
			"base_url", "allow_private_network", "default_request_timeout_in_seconds",
			"stream_idle_timeout_in_seconds", "max_retries", "retry_backoff_initial", "retry_backoff_max",
		),
		"concurrency_and_buffer_size": settings("concurrency", "buffer_size"),
		"on_client_disconnect":        settings("unary", "stream"),
		"passthrough":                 settings("allowed_routes"),
		"ignore_provider_cost":        plain{},
		"openai_config":               settings("disable_store"),
		"custom_provider_config": object{
			"base_provider_type": plain{},
			"allowed_requests":   settings("chat_completion", "chat_completion_stream", "embedding"),
		},
	}},
}

var store = object{
	"enabled": plain{},
	"type":    plain{},
	"config":  settings("host", "port", "user", "password", "db_name", "ssl_mode"),
}

// providerName is the form of a provider name. The gateway converts names to lower
// case, so a name in upper case would hide which provider it configures.
var providerName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func settings(keys ...string) object {
	shape := object{}
	for _, key := range keys {
		shape[key] = plain{}
	}
	return shape
}

// onlyReviewedKeys compares the document with the profile. It reports under rule 6
// what that rule names, and everything else under rule 7.
func (c *checker) onlyReviewedKeys() {
	c.compare("", c.root, profile)
}

func (c *checker) compare(path string, value, shape any) {
	switch shape := shape.(type) {
	case object:
		c.compareMembers(path, value, func(key string) (any, bool) {
			member, listed := shape[key]
			return member, listed
		})
	case named:
		c.compareMembers(path, value, func(key string) (any, bool) {
			return shape.member, providerName.MatchString(key)
		})
	case []any:
		list, ok := value.([]any)
		if !ok {
			c.fail(7, path, "must be a list")
		}
		for i, item := range list {
			c.compare(path+"["+strconv.Itoa(i)+"]", item, shape[0])
		}
	case empty:
	default:
		if !isPlain(value) {
			c.fail(7, path, "must be a plain value or a list of plain values")
		}
	}
}

func (c *checker) compareMembers(path string, value any, shapeOf func(key string) (any, bool)) {
	members, ok := value.(object)
	if !ok {
		c.fail(7, path, "must be an object")
	}
	for _, key := range sortedKeys(members) {
		child := join(path, key)
		if shape, listed := shapeOf(key); listed {
			c.compare(child, members[key], shape)
			continue
		}
		if parent, restricted := placement[key]; restricted {
			c.fail(6, child, "belongs under %s", parent)
		} else if path == "" && !slices.Contains(topLevelKeys, key) {
			c.fail(6, child, "is not a top-level key of the v2.9.2 configuration schema")
		} else {
			c.fail(7, child, "is not part of the reviewed profile; keys must match it exactly, in lower case")
		}
	}
}

func isPlain(value any) bool {
	list, isList := value.([]any)
	if !isList {
		_, isObject := value.(object)
		return !isObject
	}
	return !slices.ContainsFunc(list, func(item any) bool {
		switch item.(type) {
		case object, []any:
			return true
		}
		return false
	})
}
