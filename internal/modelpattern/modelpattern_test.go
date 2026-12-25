package modelpattern

import "testing"

func TestValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		wantErr bool
	}{
		{"gpt-4o", false},
		{"claude-*", false},
		{"*", false},
		{"gpt-5*", false},
		{"a*b", true},
		{"*a", true},
		{"claude-**", true},
		{"cl aude-*", true},
		{"claude-é*", true},
	}
	for _, tt := range tests {
		if err := Validate(tt.name); (err != nil) != tt.wantErr {
			t.Errorf("Validate(%q) error = %v, wantErr %v", tt.name, err, tt.wantErr)
		}
	}
}

func TestLongestAndMatch(t *testing.T) {
	t.Parallel()
	patterns := []string{"claude-*", "claude-opus-*", "*"}
	tests := []struct {
		id, want string
		ok       bool
	}{
		{"claude-opus-9", "claude-opus-*", true},
		{"claude-haiku-1", "claude-*", true},
		{"gpt-1", "*", true},
		{"bad id", "", false},
		{"", "", false},
		{"org/model-1.5", "*", true},
		{"claude-a..b", "claude-*", true},
		{"claude-/.hidden/...", "claude-*", true},
		{"claude-/..", "", false},
		{"claude-/../../x", "", false},
		{"claude-/./x", "", false},
		{"..", "", false},
		{".", "", false},
		{"../x", "", false},
	}
	for _, tt := range tests {
		got, ok := Longest(patterns, tt.id)
		if got != tt.want || ok != tt.ok {
			t.Errorf("Longest(%q) = %q, %v; want %q, %v", tt.id, got, ok, tt.want, tt.ok)
		}
	}
	if Match("claude-*", "claude-*") {
		t.Error("a pattern name must not match as an id")
	}
}

func TestCovered(t *testing.T) {
	t.Parallel()
	tests := []struct {
		list []string
		name string
		want bool
	}{
		{[]string{"claude-*"}, "claude-3", true},
		{[]string{"claude-*"}, "claude-*", true},
		{[]string{"claude-*"}, "claude-opus-*", true},
		{[]string{"claude-opus-*"}, "claude-*", false},
		{[]string{"claude-3"}, "claude-3", true},
		{[]string{"claude-3"}, "claude-4", false},
		{[]string{"*"}, "anything", true},
		{[]string{"*"}, "exact/../name", true},
		{nil, "x", false},
	}
	for _, tt := range tests {
		if got := Covered(tt.list, tt.name, IsPattern); got != tt.want {
			t.Errorf("Covered(%v, %q) = %v, want %v", tt.list, tt.name, got, tt.want)
		}
	}
}

func TestAllowedProvider(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"openai", "anthropic", "gemini", "vertex", "vllm", "ollama", "custom"} {
		if !AllowedProvider(p) {
			t.Errorf("AllowedProvider(%q) = false", p)
		}
	}
	for _, p := range []string{"bedrock", "azure", ""} {
		if AllowedProvider(p) {
			t.Errorf("AllowedProvider(%q) = true", p)
		}
	}
}

func TestIsValidPattern(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{"claude-*": true, "*": true, "foo**": false, "a*b": false, "plain": false, "bad id*": false} {
		if got := IsValidPattern(name); got != want {
			t.Errorf("IsValidPattern(%q) = %v, want %v", name, got, want)
		}
	}
}
