package proxy

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/pii/ner"
)

// cueModel is a model detector that, like a real one, recognizes a name only
// where its context says it is one.
type cueModel struct{}

// Detect implements pii.ModelDetector.
func (cueModel) Detect(_ context.Context, _ string, texts []string) ([][]ner.Span, error) {
	const cue, name = "I am ", "Quorvath"
	out := make([][]ner.Span, len(texts))
	for i, text := range texts {
		if at := strings.Index(text, cue+name); at >= 0 {
			start := at + len(cue)
			out[i] = []ner.Span{{Start: start, End: start + len(name), Type: "NAME", Score: 0.99}}
		}
	}
	return out, nil
}

// The request is anonymized as a whole: a name learned from a field that is
// dropped before sending is still masked in the fields that are sent.
func TestPII_NameFromDroppedFieldStaysMasked(t *testing.T) {
	t.Parallel()

	ext, last, _ := precheckUpstream(t)
	h := piiChainHandler(t, &Model{Name: "m", Provider: "openai", Type: "chat", BaseURL: ext.URL, APIKey: "k", DropParams: []string{"stop"}})
	rules, err := pii.NewRegexDetector(pii.DefaultPatterns())
	if err != nil {
		t.Fatalf("NewRegexDetector: %v", err)
	}
	h.PIIEngine = pii.NewEngine(piiTestSecret, []pii.Detector{rules}).WithModel(cueModel{}, pii.ModelOptions{})

	status, resp := postChat(t, h, `{"model":"m","stop":["I am Quorvath"],"messages":[{"role":"user","content":"write to Quorvath today"}]}`)
	if status != http.StatusOK {
		t.Fatalf("status = %d, body %s", status, resp)
	}
	sent := string(*last)
	if strings.Contains(sent, "Quorvath") || strings.Contains(sent, `"stop"`) || !strings.Contains(sent, "PII_NM_") {
		t.Errorf("upstream body = %s", sent)
	}
}

func TestPII_ContentFieldNamesAreNotJudged(t *testing.T) {
	t.Parallel()

	// A word list can hold any of these words.
	words, err := pii.NewRegexDetector([]pii.Pattern{{Type: "CUSTOM", Regexp: `\b(documents|query|queries|texts|items|input)\b`}})
	if err != nil {
		t.Fatalf("NewRegexDetector: %v", err)
	}
	for name, path := range map[string]string{"chat": "chat/completions", "messages": "messages"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ext, _, calls := precheckUpstream(t)
			reg := piiRegistryExternal(t, ext.URL)
			if path == "messages" {
				reg.models["ext-model"].Provider = "anthropic"
			}
			h := piiHandler(t, reg)
			h.PIIEngine = pii.NewEngine(piiTestSecret, []pii.Detector{words})
			body := `{"model":"ext-model","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"documents":["a"],"query":"b","queries":["c"],"texts":["d"],"items":["e"]`
			if path == "messages" {
				body += `,"input":"f"`
			}
			status, resp := postProxy(t, h, path, body+`}`)
			if status != http.StatusOK || atomic.LoadInt32(calls) != 1 {
				t.Errorf("status = %d body %s", status, resp)
			}
		})
	}
}

// A field that is merely named like a tool field hides nothing.
func TestPII_ToolNamedDocumentFieldHidesNothing(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"token ids":     `{"model":"ext-model","query":"q","documents":[{"tools":{"input_ids":[9906]}}]}`,
		"prompt embeds": `{"model":"ext-model","query":"q","documents":[{"tool_calls":[{"prompt_embeds":"UEsDBAAA"}]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ext, _, calls := precheckUpstream(t)
			status, resp := postProxy(t, piiHandler(t, piiRegistryExternal(t, ext.URL)), "score", body)
			if status != http.StatusBadRequest || errorCode(t, resp) != "token_input_not_anonymizable" {
				t.Errorf("status = %d body %s", status, resp)
			}
			if atomic.LoadInt32(calls) != 0 {
				t.Error("upstream was called")
			}
		})
	}
}

// Media parts count in the content fields of every OpenAI shaped request, and
// only as parts of a content list.
func TestPII_ScoreMediaCheck(t *testing.T) {
	t.Parallel()

	const image = `[{"content":[{"type":"IMAGE_URL","x":1}]}]`
	const upper = `[{"content":[{"Type":"Video_URL"}]}]`
	tests := []struct {
		name, path, body string
		status           int
	}{
		{"upper case type", "rerank", `{"model":"ext-model","query":"q","documents":` + image + `}`, http.StatusBadRequest},
		{"texts", "score", `{"model":"ext-model","texts":` + upper + `}`, http.StatusBadRequest},
		{"items", "score", `{"model":"ext-model","items":` + image + `}`, http.StatusBadRequest},
		{"token ids in items", "rerank", `{"model":"ext-model","items":[9906]}`, http.StatusBadRequest},
		{"chat", "chat/completions", `{"model":"ext-model","messages":[{"role":"user","content":"hi"}],"documents":` + image + `}`, http.StatusBadRequest},
		{"completions", "completions", `{"model":"ext-model","prompt":"hi","documents":` + image + `}`, http.StatusBadRequest},
		{"media member without type", "chat/completions", `{"model":"ext-model","messages":[],"documents":[{"content":[{"image_url":{"url":"x"}}]}]}`, http.StatusBadRequest},
		{"metadata", "chat/completions", `{"model":"ext-model","messages":[{"role":"user","content":"hi"}],"query":{"type":"image_url","image_url":"a","content":"b"}}`, http.StatusOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ext, _, _ := precheckUpstream(t)
			status, resp := postProxy(t, piiHandler(t, piiRegistryExternal(t, ext.URL)), tc.path, tc.body)
			if status != tc.status {
				t.Errorf("status = %d, want %d; body %s", status, tc.status, resp)
			}
		})
	}
}

func TestPII_RefusedFieldNameIsReportedByPosition(t *testing.T) {
	t.Parallel()

	tests := map[string]struct{ path, body, position string }{
		"top level": {
			"chat/completions", `{"model":"ext-model","messages":[{"role":"user","content":"hi"}],"` + piiTestEmail + `":1}`,
			"unknown top-level field #3",
		},
		"nested": {
			"chat/completions", `{"model":"ext-model","messages":[{"role":"user","content":"hi"}],"extra":{"` + piiTestEmail + `":1}}`,
			"nested field under top-level field #3",
		},
		"native": {
			"messages", `{"model":"ext-model","max_tokens":5,"` + piiTestEmail + `":1,"messages":[{"role":"user","content":"hi"}]}`,
			"unknown top-level field #3",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ext, _, calls := precheckUpstream(t)
			reg := piiRegistryExternal(t, ext.URL)
			if tc.path == "messages" {
				reg.models["ext-model"].Provider = "anthropic"
			}
			h := piiHandler(t, reg)
			var logged bytes.Buffer
			h.Log = slog.New(slog.NewTextHandler(&logged, nil))

			status, resp := postProxy(t, h, tc.path, tc.body)
			if status != http.StatusUnprocessableEntity || !strings.Contains(resp, "a field name was refused") {
				t.Errorf("status = %d body %s", status, resp)
			}
			if atomic.LoadInt32(calls) != 0 {
				t.Error("upstream was called")
			}
			out := logged.String()
			if !strings.Contains(out, "level=WARN") || !strings.Contains(out, tc.position) {
				t.Errorf("log = %s", out)
			}
			if strings.Contains(out, piiTestEmail) || strings.Contains(resp, piiTestEmail) {
				t.Errorf("the name leaked: log %s, response %s", out, resp)
			}
		})
	}
}

// A fallback that can never serve the content does not change the answer.
func TestPII_UnusableFallbackDoesNotChangeTheAnswer(t *testing.T) {
	t.Parallel()

	bodies := map[string]struct{ path, body string }{
		"token input": {"embeddings", `{"model":"m","input":[9906]}`},
		"attachment":  {"chat/completions", `{"model":"m","messages":[{"role":"user","content":[` + piiAttachmentImage + `]}]}`},
	}
	// The private deployment is unavailable in every case. "open" is whether
	// it belongs to the model or to its fallback.
	layouts := map[string]struct {
		ownInternal, fallback, internalFallback bool
		code                                    string
	}{
		"no fallback":          {ownInternal: true, code: "circuit_open"},
		"unusable fallback":    {ownInternal: true, fallback: true, code: "circuit_open"},
		"unavailable fallback": {internalFallback: true, fallback: true, code: "circuit_open"},
		"only excluded paths":  {fallback: true},
	}
	for bodyName, req := range bodies {
		for layoutName, layout := range layouts {
			t.Run(bodyName+", "+layoutName, func(t *testing.T) {
				t.Parallel()
				ext, _, calls := precheckUpstream(t)
				external := Deployment{Name: "external", Provider: "openai", BaseURL: ext.URL, APIKey: "k"}
				internal := Deployment{Name: "internal", Provider: "vllm", BaseURL: ext.URL, APIKey: "k", destPrivate: true}
				primary := &Model{Name: "m", Type: "chat", Strategy: "round-robin", Deployments: []Deployment{external}}
				if layout.ownInternal {
					primary.Deployments = append(primary.Deployments, internal)
				}
				reg := &Registry{models: map[string]*Model{"m": primary}, aliases: map[string]string{}}
				if layout.fallback {
					second := external
					if layout.internalFallback {
						second = internal
					}
					primary.FallbackModelName = "f"
					reg.models["f"] = &Model{Name: "f", Type: "chat", Strategy: "round-robin", Deployments: []Deployment{second}}
				}
				reg.rebuildSorted()
				h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
				h.PIIEngine = newTestPIIEngine(t)
				h.FallbackMaxDepth = 1
				h.Router = withoutPicker{name: "internal"}

				want := layout.code
				if want == "" {
					want = "attachments_not_anonymizable"
					if bodyName == "token input" {
						want = "token_input_not_anonymizable"
					}
				}
				_, resp := postProxy(t, h, req.path, req.body)
				if got := errorCode(t, resp); got != want {
					t.Errorf("code = %s, want %s: %s", got, want, resp)
				}
				if atomic.LoadInt32(calls) != 0 {
					t.Error("upstream was called")
				}
			})
		}
	}
}
