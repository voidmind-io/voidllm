package pii

import (
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

const nativeTestEmail = "max.mustermann@example.com"

// anonNative runs AnonymizeNative on a fresh filter.
func anonNative(t *testing.T, format NativeFormat, body string) (string, *Filter, error) {
	t.Helper()
	f := newTestFilter(t)
	out, err := f.AnonymizeNative(format, []byte(body))
	return string(out), f, err
}

func TestAnonymizeNative_Messages(t *testing.T) {
	t.Parallel()
	e := nativeTestEmail
	tests := []struct {
		name string
		body string
		// wantErr rejects the request; otherwise redact tells whether the email
		// must be replaced by a pseudonym.
		wantErr bool
		redact  bool
		// keep lists substrings that must survive unchanged.
		keep []string
	}{
		{name: "system string", body: `{"model":"m","system":"mail ` + e + `","messages":[]}`, redact: true},
		{name: "system blocks", body: `{"model":"m","system":[{"type":"text","text":"mail ` + e + `","cache_control":{"type":"ephemeral"}}],"messages":[]}`, redact: true, keep: []string{"ephemeral"}},
		{name: "message string", body: `{"model":"m","messages":[{"role":"user","content":"mail ` + e + `"}]}`, redact: true, keep: []string{`"role":"user"`}},
		{name: "text block", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"mail ` + e + `"}]}]}`, redact: true},
		{name: "text block citations", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"text","text":"x","citations":[{"type":"search_result_location","cited_text":"` + e + `"}]}]}]}`, redact: true},
		{name: "tool_use input", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"send_mail","input":{"to":"` + e + `","cc":["` + e + `"],"n":3}}]}]}`, redact: true, keep: []string{`"name":"send_mail"`, `"id":"toolu_1"`}},
		{name: "tool_result string", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"from ` + e + `"}]}]}`, redact: true, keep: []string{"toolu_1"}},
		{name: "tool_result blocks", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","is_error":false,"content":[{"type":"text","text":"from ` + e + `"}]}]}]}`, redact: true},
		{name: "search_result", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"search_result","source":"https://x.example","title":"t","content":[{"type":"text","text":"` + e + `"}]}]}]}`, redact: true},
		{name: "tools description", body: `{"model":"m","messages":[],"tools":[{"name":"lookup","description":"find ` + e + `","input_schema":{"type":"object","properties":{"q":{"type":"string","description":"` + e + `"}}}}]}`, redact: true, keep: []string{`"name":"lookup"`}},
		{name: "typed client tool", body: `{"model":"m","messages":[],"tools":[{"type":"bash_20250124","name":"bash"}]}`, keep: []string{"bash_20250124"}},
		{name: "tool_choice", body: `{"model":"m","messages":[],"tool_choice":{"type":"tool","name":"lookup"}}`, keep: []string{`"name":"lookup"`}},
		{name: "metadata", body: `{"model":"m","messages":[],"metadata":{"user_id":"` + e + `"}}`, redact: true},
		{name: "stop sequences", body: `{"model":"m","messages":[],"stop_sequences":["` + e + `"]}`, redact: true},
		{name: "count_tokens shape", body: `{"model":"m","messages":[{"role":"user","content":"` + e + `"}]}`, redact: true},
		{name: "no pii untouched", body: `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hello"}]}`, keep: []string{`"max_tokens":5`}},
		{name: "signed thinking verbatim", body: `{"model":"m","messages":[{"role":"user","content":"` + e + `"},{"role":"assistant","content":[{"type":"thinking","thinking":"the user wrote PII_EM_aaaaaaaaaaaaaaaaaaaaaaaa","signature":"EqQB=="},{"type":"tool_use","id":"t","name":"x","input":{}}]}]}`, redact: true, keep: []string{`"signature":"EqQB=="`, "the user wrote PII_EM_aaaaaaaaaaaaaaaaaaaaaaaa"}},
		{name: "redacted thinking verbatim", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"redacted_thinking","data":"EmwKAhg="}]}]}`, keep: []string{"EmwKAhg="}},
		{name: "thinking with original", body: `{"model":"m","messages":[{"role":"user","content":"` + e + `"},{"role":"assistant","content":[{"type":"thinking","thinking":"I will write to ` + e + `","signature":"sig"}]}]}`, wantErr: true},
		{name: "thinking without signature", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"x"}]}]}`, wantErr: true},
		{name: "thinking extra field", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"x","signature":"s","note":"` + e + `"}]}]}`, wantErr: true},
		{name: "redacted thinking extra field", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"redacted_thinking","data":"d","note":"` + e + `"}]}]}`, wantErr: true},
		{name: "image block", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}]}`, wantErr: true},
		{name: "document block", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","data":"` + e + `"}}]}]}`, wantErr: true},
		{name: "image in tool_result", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}]}]}`, wantErr: true},
		{name: "unknown block type", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"fancy","text":"` + e + `"}]}]}`, wantErr: true},
		{name: "server tool block", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"server_tool_use","id":"s","name":"web_search","input":{"query":"` + e + `"}}]}]}`, wantErr: true},
		{name: "block without type", body: `{"model":"m","messages":[{"role":"user","content":[{"text":"` + e + `"}]}]}`, wantErr: true},
		{name: "tool_use in system", body: `{"model":"m","system":[{"type":"tool_use","id":"t","name":"x","input":{}}],"messages":[]}`, wantErr: true},
		{name: "server tool declared", body: `{"model":"m","messages":[],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`, wantErr: true},
		{name: "tool name with pii", body: `{"model":"m","messages":[],"tools":[{"name":"` + e + `","description":"d"}]}`, wantErr: true},
		{name: "tool_choice name with pii", body: `{"model":"m","messages":[],"tool_choice":{"type":"tool","name":"` + e + `"}}`, wantErr: true},
		{name: "mcp servers", body: `{"model":"m","messages":[],"mcp_servers":[{"type":"url","url":"https://x.example","name":"s"}]}`, wantErr: true},
		{name: "content wrong type", body: `{"model":"m","messages":[{"role":"user","content":42}]}`, wantErr: true},
		{name: "system wrong type", body: `{"model":"m","system":42,"messages":[]}`, wantErr: true},
		{name: "message not object", body: `{"model":"m","messages":["` + e + `"]}`, wantErr: true},
		{name: "duplicate keys", body: `{"model":"m","messages":[{"role":"user","content":"a","content":"` + e + `"}]}`, wantErr: true},
		{name: "not an object", body: `["` + e + `"]`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out, f, err := anonNative(t, NativeMessages, tt.body)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("want error, got output %s", out)
				}
				if strings.Contains(err.Error(), nativeTestEmail) {
					t.Errorf("error leaks content: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !jsonx.Valid([]byte(out)) {
				t.Fatalf("output is not valid JSON: %s", out)
			}
			if tt.redact {
				if strings.Contains(out, nativeTestEmail) {
					t.Errorf("original email still present: %s", out)
				}
				if !f.Touched() {
					t.Errorf("filter recorded no pseudonym")
				}
			}
			for _, k := range tt.keep {
				if !strings.Contains(out, k) {
					t.Errorf("output lost %q: %s", k, out)
				}
			}
		})
	}
}

func TestAnonymizeNative_Responses(t *testing.T) {
	t.Parallel()
	e := nativeTestEmail
	tests := []struct {
		name    string
		body    string
		wantErr bool
		redact  bool
		keep    []string
	}{
		{name: "input string", body: `{"model":"m","input":"mail ` + e + `"}`, redact: true},
		{name: "instructions", body: `{"model":"m","instructions":"mail ` + e + `","input":"hi"}`, redact: true},
		{name: "message string content", body: `{"model":"m","input":[{"role":"user","content":"mail ` + e + `"}]}`, redact: true, keep: []string{`"role":"user"`}},
		{name: "message typed parts", body: `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"mail ` + e + `"}]}]}`, redact: true},
		{name: "assistant output_text", body: `{"model":"m","input":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + e + `","annotations":[]}]}]}`, redact: true},
		{name: "refusal part", body: `{"model":"m","input":[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"` + e + `"}]}]}`, redact: true},
		{name: "function_call arguments", body: `{"model":"m","input":[{"type":"function_call","call_id":"call_1","name":"send_mail","arguments":"{\"to\":\"` + e + `\"}"}]}`, redact: true, keep: []string{`"name":"send_mail"`, "call_1"}},
		{name: "function_call_output string", body: `{"model":"m","input":[{"type":"function_call_output","call_id":"call_1","output":"from ` + e + `"}]}`, redact: true},
		{name: "function_call_output parts", body: `{"model":"m","input":[{"type":"function_call_output","call_id":"call_1","output":[{"type":"input_text","text":"` + e + `"}]}]}`, redact: true},
		{name: "tools function", body: `{"model":"m","input":"x","tools":[{"type":"function","name":"lookup","description":"find ` + e + `","parameters":{"type":"object","properties":{"q":{"type":"string","description":"` + e + `"}}}}]}`, redact: true, keep: []string{`"name":"lookup"`}},
		{name: "custom tool declared", body: `{"model":"m","input":"x","tools":[{"type":"custom","name":"apply_patch","description":"patch ` + e + `","format":{"type":"grammar","syntax":"lark","definition":"start: /.+/"}}]}`, redact: true, keep: []string{`"name":"apply_patch"`, "lark"}},
		{name: "custom_tool_call", body: `{"model":"m","input":[{"type":"custom_tool_call","call_id":"c","name":"apply_patch","input":"*** add ` + e + `"}]}`, redact: true, keep: []string{`"name":"apply_patch"`}},
		{name: "custom_tool_call_output", body: `{"model":"m","input":[{"type":"custom_tool_call_output","call_id":"c","output":"done ` + e + `"}]}`, redact: true},
		{name: "custom_tool_call name with pii", body: `{"model":"m","input":[{"type":"custom_tool_call","call_id":"c","name":"` + e + `","input":"x"}]}`, wantErr: true},
		{name: "tool_choice function", body: `{"model":"m","input":"x","tool_choice":{"type":"function","name":"lookup"}}`, keep: []string{`"name":"lookup"`}},
		{name: "tool_choice string", body: `{"model":"m","input":"x","tool_choice":"auto"}`, keep: []string{`"auto"`}},
		{name: "tool_choice allowed tools", body: `{"model":"m","input":"x","tool_choice":{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"lookup"}]}}`, keep: []string{`"name":"lookup"`}},
		{name: "metadata", body: `{"model":"m","input":"x","metadata":{"k":"` + e + `"}}`, redact: true},
		{name: "user", body: `{"model":"m","input":"x","user":"` + e + `"}`, redact: true},
		{name: "text format schema", body: `{"model":"m","input":"x","text":{"format":{"type":"json_schema","name":"out","schema":{"description":"` + e + `"}}}}`, redact: true, keep: []string{`"name":"out"`}},
		{name: "reasoning item verbatim", body: `{"model":"m","input":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"thinking about PII_EM_bbbbbbbbbbbbbbbbbbbbbbbb"}],"encrypted_content":"gAAAA"},{"role":"user","content":"` + e + `"}]}`, redact: true, keep: []string{"gAAAA", "thinking about PII_EM_bbbbbbbbbbbbbbbbbbbbbbbb"}},
		{name: "reasoning with original", body: `{"model":"m","input":[{"role":"user","content":"` + e + `"},{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"writing to ` + e + `"}]}]}`, wantErr: true},
		{name: "reasoning extra field", body: `{"model":"m","input":[{"type":"reasoning","id":"rs_1","summary":[],"note":"` + e + `"}]}`, wantErr: true},
		{name: "input_image part", body: `{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]}]}`, wantErr: true},
		{name: "input_file part", body: `{"model":"m","input":[{"role":"user","content":[{"type":"input_file","file_id":"f"}]}]}`, wantErr: true},
		{name: "image in function output", body: `{"model":"m","input":[{"type":"function_call_output","call_id":"c","output":[{"type":"input_image","image_url":"x"}]}]}`, wantErr: true},
		{name: "item reference", body: `{"model":"m","input":[{"type":"item_reference","id":"msg_1"}]}`, wantErr: true},
		{name: "hosted tool item", body: `{"model":"m","input":[{"type":"web_search_call","id":"ws_1","status":"completed"}]}`, wantErr: true},
		{name: "hosted tool declared", body: `{"model":"m","input":"x","tools":[{"type":"web_search"}]}`, wantErr: true},
		{name: "tool name with pii", body: `{"model":"m","input":"x","tools":[{"type":"function","name":"` + e + `"}]}`, wantErr: true},
		{name: "call name with pii", body: `{"model":"m","input":[{"type":"function_call","call_id":"c","name":"` + e + `","arguments":"{}"}]}`, wantErr: true},
		{name: "previous_response_id", body: `{"model":"m","input":"x","previous_response_id":"resp_1"}`, wantErr: true},
		{name: "content wrong type", body: `{"model":"m","input":[{"role":"user","content":7}]}`, wantErr: true},
		{name: "part without type", body: `{"model":"m","input":[{"role":"user","content":[{"text":"` + e + `"}]}]}`, wantErr: true},
		{name: "input wrong type", body: `{"model":"m","input":7}`, wantErr: true},
		{name: "no pii untouched", body: `{"model":"m","input":"hello","stream":true}`, keep: []string{`"stream":true`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out, f, err := anonNative(t, NativeResponses, tt.body)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("want error, got output %s", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !jsonx.Valid([]byte(out)) {
				t.Fatalf("output is not valid JSON: %s", out)
			}
			if tt.redact {
				if strings.Contains(out, nativeTestEmail) {
					t.Errorf("original email still present: %s", out)
				}
				if !f.Touched() {
					t.Errorf("filter recorded no pseudonym")
				}
			}
			for _, k := range tt.keep {
				if !strings.Contains(out, k) {
					t.Errorf("output lost %q: %s", k, out)
				}
			}
		})
	}
}

func TestAnonymizeNative_UnknownFormat(t *testing.T) {
	t.Parallel()
	f := newTestFilter(t)
	if _, err := f.AnonymizeNative(NativeFormat(0), []byte(`{"model":"m"}`)); err == nil {
		t.Fatal("want error for unknown format")
	}
}

// TestAnonymizeNative_Deterministic checks that the same value gets the same
// pseudonym in every position, so a pseudonymized history stays consistent
// from turn to turn.
func TestAnonymizeNative_Deterministic(t *testing.T) {
	t.Parallel()
	body := `{"model":"m","system":"` + nativeTestEmail + `","messages":[{"role":"user","content":"` + nativeTestEmail + `"}]}`
	out, f, err := anonNative(t, NativeMessages, body)
	if err != nil {
		t.Fatalf("AnonymizeNative: %v", err)
	}
	if len(f.rev) != 1 {
		t.Fatalf("want one pseudonym, got %d", len(f.rev))
	}
	for p := range f.rev {
		if strings.Count(out, p) != 2 {
			t.Errorf("pseudonym used %d times, want 2: %s", strings.Count(out, p), out)
		}
	}
}
