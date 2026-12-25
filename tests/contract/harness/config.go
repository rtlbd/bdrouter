package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

// PatchOp is one operation of an RFC 6902 JSON patch. Only add, replace and
// remove exist, and as in the RFC the last two fail when the path is absent, so
// a misspelled path cannot go unnoticed.
type PatchOp struct {
	Op    string
	Path  string
	Value any
}

// Add sets an object member, inserts a list element, or appends with "/-".
func Add(path string, value any) PatchOp { return PatchOp{"add", path, value} }

// Replace changes a value that exists.
func Replace(path string, value any) PatchOp { return PatchOp{"replace", path, value} }

// Remove deletes a value that exists.
func Remove(path string) PatchOp { return PatchOp{Op: "remove", Path: path} }

// BuiltInProvider declares a built-in provider (for example "openai") that talks
// to the mock upstream with the mock's key, and allows it on the managed-default
// virtual key. Its passthrough block is the empty one of the hardening profile;
// patch it afterwards to test another one.
func BuiltInProvider(name string, models ...string) []PatchOp {
	keyID := name + "-key"
	return []PatchOp{
		Add("/providers/"+name, map[string]any{
			"keys": []any{map[string]any{
				"id": keyID, "name": keyID, "value": "env.MOCK_UPSTREAM_API_KEY", "models": models, "weight": 1,
			}},
			"network_config": map[string]any{
				"base_url": "http://mock-upstream:8080", "allow_private_network": true,
			},
			"passthrough": map[string]any{"allowed_routes": []any{}},
		}),
		Add("/governance/virtual_keys/0/provider_configs/-", map[string]any{
			"provider": name, "allowed_models": models, "key_ids": []any{keyID},
		}),
	}
}

func applyPatch(document []byte, patch []PatchOp) ([]byte, error) {
	var root any
	if err := json.Unmarshal(document, &root); err != nil {
		return nil, err
	}
	for _, op := range patch {
		if !strings.HasPrefix(op.Path, "/") {
			return nil, fmt.Errorf("%s %q: the path must start with /", op.Op, op.Path)
		}
		// Through JSON, so that later operations can descend into the value.
		value, err := toJSON(op.Value)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", op.Op, op.Path, err)
		}
		tokens := strings.Split(op.Path[1:], "/")
		for i, token := range tokens {
			tokens[i] = strings.NewReplacer("~1", "/", "~0", "~").Replace(token)
		}
		if root, err = patchAt(root, tokens, op.Op, value); err != nil {
			return nil, fmt.Errorf("%s %s: %w", op.Op, op.Path, err)
		}
	}
	return json.MarshalIndent(root, "", "  ")
}

// patchAt applies one operation below node and returns the new node.
func patchAt(node any, path []string, op string, value any) (any, error) {
	key, last := path[0], len(path) == 1
	switch node := node.(type) {
	case map[string]any:
		child, exists := node[key]
		switch {
		case !exists && (!last || op != "add"):
			return nil, fmt.Errorf("%q does not exist", key)
		case !last:
			changed, err := patchAt(child, path[1:], op, value)
			node[key] = changed
			return node, err
		case op == "remove":
			delete(node, key)
		default:
			node[key] = value
		}
		return node, nil
	case []any:
		if last && op == "add" && key == "-" {
			return append(node, value), nil
		}
		i, err := strconv.Atoi(key)
		if err != nil || i < 0 || i > len(node) || (i == len(node) && (!last || op != "add")) {
			return nil, fmt.Errorf("%q is not an element of a list of %d", key, len(node))
		}
		switch {
		case !last:
			node[i], err = patchAt(node[i], path[1:], op, value)
			return node, err
		case op == "add":
			return slices.Insert(node, i, value), nil
		case op == "remove":
			return slices.Delete(node, i, i+1), nil
		default:
			node[i] = value
			return node, nil
		}
	default:
		return nil, fmt.Errorf("%q is below a value that is neither an object nor a list", key)
	}
}

// toJSON returns v as encoding/json decodes it.
func toJSON(v any) (any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	err = json.Unmarshal(data, &out)
	return out, err
}

// readEnvFile reads KEY=VALUE lines and ignores comments.
func readEnvFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: a fixed file of this repository.
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if key, value, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			env[key] = value
		}
	}
	return env, nil
}
