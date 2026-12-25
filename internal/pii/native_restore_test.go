package pii

import (
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// nativeFilterWith returns a filter that issued pseudonyms for the given
// (type, value) pairs and the pseudonyms in order.
func nativeFilterWith(t *testing.T, pairs ...string) (*Filter, []string) {
	t.Helper()
	f := newTestFilter(t)
	var ps []string
	for i := 0; i+1 < len(pairs); i += 2 {
		p, err := f.pseudonymFor(pairs[i], pairs[i+1])
		if err != nil {
			t.Fatalf("pseudonymFor: %v", err)
		}
		ps = append(ps, p)
	}
	return f, ps
}

func TestRestoreNative(t *testing.T) {
	t.Parallel()
	_, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail, "NAME", `Max "Mad" Mustermann`)
	email, name := ps[0], ps[1]

	tests := []struct {
		name    string
		body    string
		want    []string
		absent  []string
		wantErr bool
	}{
		{
			name:   "messages text and tool_use input",
			body:   `{"type":"message","content":[{"type":"text","text":"write to ` + email + `"},{"type":"tool_use","id":"t","name":"x","input":{"to":"` + email + `","who":"` + name + `"}}]}`,
			want:   []string{"write to " + nativeTestEmail, `"who":"Max \"Mad\" Mustermann"`},
			absent: []string{email, name},
		},
		{
			name:   "thinking stays pseudonymized",
			body:   `{"content":[{"type":"thinking","thinking":"it is ` + email + `","signature":"sig"},{"type":"text","text":"` + email + `"}]}`,
			want:   []string{"it is " + email, nativeTestEmail},
			absent: []string{"it is " + nativeTestEmail},
		},
		{
			name:   "redacted thinking untouched",
			body:   `{"content":[{"type":"redacted_thinking","data":"` + email + `"}]}`,
			want:   []string{`"data":"` + email + `"`},
			absent: []string{nativeTestEmail},
		},
		{
			name:   "responses output text and annotations",
			body:   `{"output":[{"type":"message","content":[{"type":"output_text","text":"` + email + `","annotations":[{"type":"url_citation","title":"` + email + `"}]}]}]}`,
			absent: []string{email},
			want:   []string{nativeTestEmail},
		},
		{
			name:   "responses function arguments are JSON-escaped",
			body:   `{"output":[{"type":"function_call","name":"f","arguments":"{\"who\":\"` + name + `\",\"to\":\"` + email + `\"}"}]}`,
			want:   []string{`\"who\":\"Max \\\"Mad\\\" Mustermann\"`},
			absent: []string{name, email},
		},
		{
			name:   "responses reasoning item untouched",
			body:   `{"output":[{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"` + email + `"}],"encrypted_content":"` + email + `"}]}`,
			want:   []string{"summary_text"},
			absent: []string{nativeTestEmail},
		},
		{
			name:   "echoed request fields",
			body:   `{"instructions":"` + email + `","metadata":{"k":"` + name + `"},"usage":{"input_tokens":3}}`,
			absent: []string{email, name},
			want:   []string{`"input_tokens":3`},
		},
		{
			name:   "error body",
			body:   `{"type":"error","error":{"type":"invalid_request_error","message":"bad ` + email + `"}}`,
			absent: []string{email},
			want:   []string{nativeTestEmail},
		},
		{
			name:   "plain text error page",
			body:   `upstream said ` + email,
			absent: []string{email},
			want:   []string{nativeTestEmail},
		},
		{
			name: "unknown canonical pseudonym",
			body: `{"content":[{"type":"text","text":"see PII_EM_0123456789abcdef01234567"}]}`,
			want: []string{"PII_EM_0123456789abcdef01234567"},
		},
		{
			name: "unknown canonical pseudonym in tool input",
			body: `{"content":[{"type":"tool_use","id":"t","name":"x","input":{"a":["PII_EM_0123456789abcdef01234567"]}}]}`,
			want: []string{"PII_EM_0123456789abcdef01234567"},
		},
		{
			name: "unknown canonical pseudonym in key",
			body: `{"content":[{"type":"tool_use","id":"t","name":"x","input":{"PII_EM_0123456789abcdef01234567":1}}]}`,
			want: []string{"PII_EM_0123456789abcdef01234567"},
		},
		{
			name:    "duplicate keys",
			body:    `{"text":"` + email + `","text":"x"}`,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail, "NAME", `Max "Mad" Mustermann`)
			out, err := f.RestoreNative([]byte(tt.body))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("want error, got %s", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("RestoreNative: %v", err)
			}
			if strings.HasPrefix(strings.TrimSpace(tt.body), "{") && !jsonx.Valid(out) {
				t.Fatalf("output is not valid JSON: %s", out)
			}
			s := string(out)
			for _, w := range tt.want {
				if !strings.Contains(s, w) {
					t.Errorf("output lacks %q: %s", w, s)
				}
			}
			for _, a := range tt.absent {
				if strings.Contains(s, a) {
					t.Errorf("output still has %q: %s", a, s)
				}
			}
		})
	}
}

func TestRestoreNative_NothingPseudonymized(t *testing.T) {
	t.Parallel()
	f := newTestFilter(t)
	body := []byte(`{"text":"PII_EM_0123456789abcdef01234567"}`)
	out, err := f.RestoreNative(body)
	if err != nil || string(out) != string(body) {
		t.Fatalf("filter without mappings must pass the body through: %q, %v", out, err)
	}
}
