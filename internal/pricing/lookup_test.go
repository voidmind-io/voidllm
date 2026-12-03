package pricing

import "testing"

func TestLookup(t *testing.T) {
	t.Parallel()
	c := fixtureCatalog(t)

	tests := []struct {
		name        string
		provider    string
		model       string
		bedrockID   string
		wantOK      bool
		wantID      string
		approximate bool
		wantInput   float64
	}{
		{"anthropic exact", "anthropic", "claude-opus-4-7", "", true, "claude-opus-4-7", false, 5},
		{"anthropic dated", "anthropic", "claude-haiku-4-5-20251001", "", true, "claude-haiku-4-5-20251001", false, 1},
		{"anthropic unknown", "anthropic", "claude-nope", "", false, "", false, 0},
		{"openai exact", "openai", "gpt-5.5", "", true, "gpt-5.5", false, 5},
		{"openai whitespace", "openai", " gpt-5.5 ", "", true, "gpt-5.5", false, 5},
		{"gemini", "gemini", "gemini-3-flash-preview", "", true, "gemini-3-flash-preview", false, 0.5},
		{"vertex exact", "vertex", "claude-opus-4-7@default", "", true, "claude-opus-4-7@default", false, 5},
		{"vertex default suffix", "vertex", "claude-opus-4-7", "", true, "claude-opus-4-7@default", false, 5},
		{"vertex gemini default", "vertex", "gemini-3-flash-preview", "", true, "gemini-3-flash-preview", false, 0.5},
		{"vertex unknown version", "vertex", "claude-opus-4-7@20250101", "", false, "", false, 0},
		{"bedrock exact", "bedrock", "x", "anthropic.claude-opus-4-7", true, "anthropic.claude-opus-4-7", false, 5.5},
		{"bedrock regional exact", "bedrock", "x", "au.anthropic.claude-haiku-5-5", true, "au.anthropic.claude-haiku-5-5", false, 0.11},
		{"bedrock strip prefix", "bedrock", "x", "eu.anthropic.claude-opus-4-7", true, "anthropic.claude-opus-4-7", false, 5.5},
		{"bedrock strip us prefix with revision", "bedrock", "x", "us.anthropic.claude-haiku-4-5-20251001-v1:0", true, "anthropic.claude-haiku-4-5-20251001-v1:0", false, 1.1},
		{"bedrock canonical fallback", "bedrock", "x", "global.anthropic.claude-haiku-5-5", true, "au.anthropic.claude-haiku-5-5", false, 0.11},
		{"bedrock canonical fallback eu", "bedrock", "x", "eu.amazon.nova-lite-v1:0", true, "apac.amazon.nova-lite-v1:0", false, 0.063},
		{"bedrock arn", "bedrock", "x", "arn:aws:bedrock:eu-central-1:123456789012:inference-profile/eu.anthropic.claude-opus-4-7", true, "anthropic.claude-opus-4-7", false, 5.5},
		{"bedrock falls back to name", "bedrock", "anthropic.claude-opus-4-7", "", true, "anthropic.claude-opus-4-7", false, 5.5},
		{"bedrock unknown", "bedrock", "x", "eu.acme.model-v1:0", false, "", false, 0},
		{"bedrock empty", "bedrock", "", "", false, "", false, 0},
		{"azure via openai id", "azure", "gpt-5.5", "", true, "gpt-5.5", true, 5},
		{"azure no openai id", "azure", "claude-opus-4-7", "", false, "", false, 0},
		{"vllm never", "vllm", "gpt-5.5", "", false, "", false, 0},
		{"ollama never", "ollama", "gpt-5.5", "", false, "", false, 0},
		{"custom never", "custom", "gpt-5.5", "", false, "", false, 0},
		{"unknown provider", "acme", "gpt-5.5", "", false, "", false, 0},
		{"empty name", "openai", "", "", false, "", false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, ok := c.Lookup(tt.provider, tt.model, tt.bedrockID)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (%+v)", ok, tt.wantOK, m)
			}
			if !ok {
				return
			}
			if m.ModelID != tt.wantID {
				t.Errorf("ModelID = %q, want %q", m.ModelID, tt.wantID)
			}
			if m.Approximate != tt.approximate {
				t.Errorf("Approximate = %v, want %v", m.Approximate, tt.approximate)
			}
			if m.Entry.Input != tt.wantInput {
				t.Errorf("Input = %v, want %v", m.Entry.Input, tt.wantInput)
			}
		})
	}
}

func TestLookup_NilCatalog(t *testing.T) {
	t.Parallel()
	var c *Catalog
	if _, ok := c.Lookup("openai", "gpt-5.5", ""); ok {
		t.Fatal("nil catalog must not match")
	}
}
