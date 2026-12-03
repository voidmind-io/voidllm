package pricing

import "testing"

func TestEmbedded_LoadsAndValidates(t *testing.T) {
	t.Parallel()
	c, err := Embedded()
	if err != nil {
		t.Fatalf("Embedded: %v", err)
	}
	if c.Source != "models.dev" || c.License != "MIT" {
		t.Errorf("attribution = %q/%q", c.Source, c.License)
	}
	for vl := range providerSources {
		if len(c.Providers[vl]) == 0 {
			t.Errorf("provider %s has no entries", vl)
		}
	}
	if c.Entries() < 100 {
		t.Errorf("entries = %d, want at least 100", c.Entries())
	}
	if _, ok := c.Lookup("anthropic", "claude-opus-4-7", ""); !ok {
		t.Error("claude-opus-4-7 missing from embedded catalog")
	}
	if _, ok := c.Lookup("openai", "gpt-5.5", ""); !ok {
		t.Error("gpt-5.5 missing from embedded catalog")
	}
}

func TestEmbedded_RoundTrip(t *testing.T) {
	t.Parallel()
	c, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	data, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	again, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if again.Entries() != c.Entries() {
		t.Errorf("entries %d != %d", again.Entries(), c.Entries())
	}
}
