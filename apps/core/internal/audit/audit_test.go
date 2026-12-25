package audit

import "testing"

// The numbers of tokens of a model go into the log, and nothing that only looks like them.
func TestFindSecretKnowsCountsOfTokens(t *testing.T) {
	for _, name := range []string{"max_output_tokens", "image_input_tokens"} {
		fields := map[string]any{name: 1, "capabilities": map[string]any{name: 1}}
		if found := findSecret(fields); found != "" {
			t.Errorf("%s counts as a secret", found)
		}
	}
	for _, name := range []string{"session_token", "tokens", "max_output_tokens_secret", "x_max_output_tokens", "Max_Output_Tokens"} {
		if findSecret(map[string]any{"list": []any{map[string]any{name: 1}}}) != name {
			t.Errorf("%s does not count as a secret", name)
		}
	}
	if findSecret(map[string]any{"max_output_tokens": map[string]any{"password": "x"}}) != "password" {
		t.Error("a secret inside a number of tokens is not found")
	}
}
