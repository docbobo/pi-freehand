package opencode_console

import "testing"

// The workspace's prompts and policy checks belong to the providers it serves;
// a session on another provider must not pay for them.
func TestServesProvider(t *testing.T) {
	// Keep the machine's own Console credential out of the test.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("OPENCODE_API_KEY", "")

	s := &service{}
	if s.servesProvider("opencode-go") {
		t.Fatal("serves a Console provider while signed out")
	}
	if s.servesProvider("openrouter") {
		t.Fatal("serves an unrelated provider while signed out")
	}

	s.set(&workspace{token: "token", models: modelsCache{Document: map[string]providerDocument{"acme": {}}}})
	for _, provider := range []string{"opencode", "opencode-go", "acme"} {
		if !s.servesProvider(provider) {
			t.Fatalf("does not serve Console provider %q", provider)
		}
	}
	for _, provider := range []string{"", "openrouter", "anthropic"} {
		if s.servesProvider(provider) {
			t.Fatalf("serves unrelated provider %q", provider)
		}
	}
}
