package bifrostlint

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// rejectRepeatedKeys reads one value and fails when an object has the same key
// twice, in any spelling of upper and lower case. The gateway matches keys without
// regard to case and merges repeated ones, so the lint would check another value than
// the one in force.
func rejectRepeatedKeys(dec *json.Decoder, path string) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	opening, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		child := path + "[]"
		if opening == '{' {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, _ := key.(string) // the decoder accepts no other key
			child = join(path, name)
			folded := strings.ToLower(name)
			if seen[folded] {
				return fmt.Errorf("the key %s is repeated", child)
			}
			seen[folded] = true
		}
		if err := rejectRepeatedKeys(dec, child); err != nil {
			return err
		}
	}
	_, err = dec.Token() // the closing delimiter
	return err
}

// lookup resolves a dotted path of object keys. It is meant for fixed paths
// whose keys contain no dot.
func lookup(root object, path string) (any, bool) {
	var current any = root
	for key := range strings.SplitSeq(path, ".") {
		obj, ok := current.(object)
		if !ok {
			return nil, false
		}
		if current, ok = obj[key]; !ok {
			return nil, false
		}
	}
	return current, true
}

func objectAt(root object, path string) object {
	v, _ := lookup(root, path)
	obj, _ := v.(object)
	return obj
}

func listAt(root object, path string) []any {
	v, _ := lookup(root, path)
	list, _ := v.([]any)
	return list
}

// eachProvider calls check for every declared provider in a stable order. An
// entry that is not an object is passed as nil and fails the checks on it.
func (c *checker) eachProvider(check func(path string, provider object)) {
	providers := objectAt(c.root, "providers")
	for _, name := range sortedKeys(providers) {
		provider, _ := providers[name].(object)
		check("providers."+name, provider)
	}
}

func sortedKeys(obj object) []string {
	return slices.Sorted(maps.Keys(obj))
}

// walk calls visit for every key of every object and, with an empty key, for every
// list item below v, in a stable order.
func walk(v any, path string, visit func(path, key string, value any)) {
	switch node := v.(type) {
	case object:
		for _, key := range sortedKeys(node) {
			child := join(path, key)
			visit(child, key, node[key])
			walk(node[key], child, visit)
		}
	case []any:
		for i, item := range node {
			child := path + "[" + strconv.Itoa(i) + "]"
			visit(child, "", item)
			walk(item, child, visit)
		}
	}
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}
