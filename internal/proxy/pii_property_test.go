package proxy

// Property tests of the request filter: invented values in random
// surroundings, serialized up to three times, sent through every filtered
// endpoint and text position. PII_PROPERTY_ROUNDS and PII_PROPERTY_SEED choose
// a larger or another run.

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

func propertyEnv(t *testing.T, name string, def int) int {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return n
}

var anyPseudonymRe = regexp.MustCompile(`PII_[A-Z]{2}_[0-9a-f]{24}`)

type obj = map[string]any

// position is one place of a request where text reaches the filter.
type position struct {
	name  string
	path  string
	build func(model, text string) obj
}

func chatMessages(msgs ...any) func(model string) obj {
	return func(model string) obj { return obj{"model": model, "messages": msgs} }
}

func userMsg(content any) obj { return obj{"role": "user", "content": content} }

func chatPos(name string, build func(model, text string) obj) position {
	return position{name: "chat/" + name, path: "/v1/chat/completions", build: build}
}

func argsOf(text string) string { return marshalString(obj{"note": text}) }

func toolCallMsg(call obj) obj {
	return obj{"role": "assistant", "content": nil, "tool_calls": []any{call}}
}

func positions() []position {
	msg := func(m func(text string) obj) func(string, string) obj {
		return func(model, text string) obj { return chatMessages(m(text))(model) }
	}
	fnCall := func(args string) obj {
		return obj{"id": "c1", "type": "function", "function": obj{"name": "f", "arguments": args}}
	}
	customCall := func(input string) obj {
		return obj{"id": "c1", "type": "custom", "custom": obj{"name": "f", "input": input}}
	}
	top := func(extra func(text string) obj) func(string, string) obj {
		return func(model, text string) obj {
			o := chatMessages(userMsg("hi"))(model)
			for k, v := range extra(text) {
				o[k] = v
			}
			return o
		}
	}
	out := []position{
		chatPos("system", msg(func(s string) obj { return obj{"role": "system", "content": s} })),
		chatPos("content", msg(func(s string) obj { return userMsg(s) })),
		chatPos("part", msg(func(s string) obj { return userMsg([]any{obj{"type": "text", "text": s}}) })),
		chatPos("assistant", msg(func(s string) obj { return obj{"role": "assistant", "content": s} })),
		chatPos("tool-result", msg(func(s string) obj { return obj{"role": "tool", "tool_call_id": "c1", "content": s} })),
		chatPos("tool-result-part", msg(func(s string) obj {
			return obj{"role": "tool", "tool_call_id": "c1", "content": []any{obj{"type": "text", "text": s}}}
		})),
		chatPos("arguments-raw", msg(func(s string) obj { return toolCallMsg(fnCall(s)) })),
		chatPos("arguments-json", msg(func(s string) obj { return toolCallMsg(fnCall(argsOf(s))) })),
		chatPos("custom-input", msg(func(s string) obj { return toolCallMsg(customCall(s)) })),
		chatPos("custom-input-json", msg(func(s string) obj { return toolCallMsg(customCall(argsOf(s))) })),
		chatPos("function-call", msg(func(s string) obj {
			return obj{"role": "assistant", "content": nil, "function_call": obj{"name": "f", "arguments": argsOf(s)}}
		})),
		chatPos("unknown-message-field", msg(func(s string) obj { return obj{"role": "user", "content": "hi", "reasoning_content": s} })),
		chatPos("unknown-nested", top(func(s string) obj { return obj{"x_vendor": obj{"list": []any{s}}} })),
		chatPos("user-field", top(func(s string) obj { return obj{"user": s} })),
		chatPos("stop", top(func(s string) obj { return obj{"stop": []any{s}} })),
		chatPos("tool-description", top(func(s string) obj {
			return obj{"tools": []any{obj{"type": "function", "function": obj{"name": "f", "description": s, "parameters": obj{"type": "object"}}}}}
		})),
		chatPos("tool-parameter-enum", top(func(s string) obj {
			property := obj{"type": "string", "enum": []any{s}}
			parameters := obj{"type": "object", "properties": obj{"a": property}}
			return obj{"tools": []any{obj{"type": "function", "function": obj{"name": "f", "parameters": parameters}}}}
		})),
	}
	simple := func(name, path string, build func(s string) obj) position {
		return position{name: name, path: path, build: func(model, text string) obj {
			o := build(text)
			o["model"] = model
			return o
		}}
	}
	out = append(out,
		simple("completions/prompt", "/v1/completions", func(s string) obj { return obj{"prompt": s} }),
		simple("completions/prompt-array", "/v1/completions", func(s string) obj { return obj{"prompt": []any{"row", s}} }),
		simple("completions/suffix", "/v1/completions", func(s string) obj { return obj{"prompt": "a", "suffix": s} }),
		simple("embeddings/input", "/v1/embeddings", func(s string) obj { return obj{"input": s} }),
		simple("embeddings/array", "/v1/embeddings", func(s string) obj { return obj{"input": []any{"a", s}} }),
		simple("rerank/query", "/v1/rerank", func(s string) obj { return obj{"query": s, "documents": []any{"a"}} }),
		simple("rerank/document", "/v1/rerank", func(s string) obj { return obj{"query": "q", "documents": []any{"a", s}} }),
		simple("rerank/document-object", "/v1/rerank", func(s string) obj { return obj{"query": "q", "documents": []any{obj{"text": s}}} }),
		simple("score/text_1", "/v1/score", func(s string) obj { return obj{"text_1": s, "text_2": "b"} }),
		simple("score/text_2", "/v1/score", func(s string) obj { return obj{"text_1": "a", "text_2": []any{s}} }),
	)
	for _, ep := range []string{"messages", "messages/count_tokens"} {
		add := func(name string, build func(s string) obj) {
			out = append(out, position{name: ep + "/" + name, path: "/v1/" + ep, build: func(model, text string) obj {
				o := build(text)
				o["model"] = model
				if _, ok := o["messages"]; !ok {
					o["messages"] = []any{userMsg("hi")}
				}
				if ep == "messages" {
					o["max_tokens"] = 10
				}
				return o
			}})
		}
		m := func(role string, content any) obj {
			return obj{"messages": []any{obj{"role": role, "content": content}}}
		}
		block := func(role string, b obj) obj { return m(role, []any{b}) }
		add("system", func(s string) obj { return obj{"system": s} })
		add("system-block", func(s string) obj { return obj{"system": []any{obj{"type": "text", "text": s}}} })
		add("content", func(s string) obj { return m("user", s) })
		add("text-block", func(s string) obj { return block("user", obj{"type": "text", "text": s}) })
		add("tool-use-input", func(s string) obj {
			return block("assistant", obj{"type": "tool_use", "id": "t1", "name": "f", "input": obj{"note": s}})
		})
		add("tool-result", func(s string) obj {
			return block("user", obj{"type": "tool_result", "tool_use_id": "t1", "content": s})
		})
		add("tool-result-block", func(s string) obj {
			return block("user", obj{"type": "tool_result", "tool_use_id": "t1", "content": []any{obj{"type": "text", "text": s}}})
		})
		add("search-result", func(s string) obj {
			return block("user", obj{"type": "search_result", "source": "s", "title": s, "content": []any{obj{"type": "text", "text": "a"}}})
		})
		add("tool-description", func(s string) obj {
			return obj{"tools": []any{obj{"name": "f", "description": s, "input_schema": obj{"type": "object"}}}}
		})
		add("schema-description", func(s string) obj {
			return obj{"tools": []any{obj{"name": "f", "input_schema": obj{"type": "object", "description": s}}}}
		})
		add("metadata", func(s string) obj { return obj{"metadata": obj{"user_id": s}} })
		add("unknown", func(s string) obj { return obj{"x_vendor": []any{s}} })
	}
	resp := func(name string, build func(s string) obj) {
		out = append(out, position{name: "responses/" + name, path: "/v1/responses", build: func(model, text string) obj {
			o := build(text)
			o["model"] = model
			o["store"] = false
			if _, ok := o["input"]; !ok {
				o["input"] = "hi"
			}
			return o
		}})
	}
	item := func(i obj) obj { return obj{"input": []any{i}} }
	resp("input", func(s string) obj { return obj{"input": s} })
	resp("instructions", func(s string) obj { return obj{"instructions": s} })
	resp("message", func(s string) obj { return item(obj{"role": "user", "content": s}) })
	resp("input-text", func(s string) obj {
		return item(obj{"type": "message", "role": "user", "content": []any{obj{"type": "input_text", "text": s}}})
	})
	resp("output-text", func(s string) obj {
		return item(obj{"type": "message", "role": "assistant", "content": []any{obj{"type": "output_text", "text": s}}})
	})
	resp("arguments-raw", func(s string) obj {
		return item(obj{"type": "function_call", "call_id": "c1", "name": "f", "arguments": s})
	})
	resp("arguments-json", func(s string) obj {
		return item(obj{"type": "function_call", "call_id": "c1", "name": "f", "arguments": argsOf(s)})
	})
	resp("function-output", func(s string) obj {
		return item(obj{"type": "function_call_output", "call_id": "c1", "output": s})
	})
	resp("function-output-part", func(s string) obj {
		return item(obj{"type": "function_call_output", "call_id": "c1", "output": []any{obj{"type": "input_text", "text": s}}})
	})
	resp("custom-input", func(s string) obj {
		return item(obj{"type": "custom_tool_call", "call_id": "c1", "name": "f", "input": s})
	})
	resp("custom-output", func(s string) obj {
		return item(obj{"type": "custom_tool_call_output", "call_id": "c1", "output": s})
	})
	resp("tool-description", func(s string) obj {
		return obj{"tools": []any{obj{"type": "function", "name": "f", "description": s, "parameters": obj{"type": "object"}}}}
	})
	resp("unknown", func(s string) obj { return obj{"x_vendor": obj{"a": s}} })
	return out
}

// sendRig sends requests through the proxy and returns what the provider got.
type sendRig struct {
	app  *fiber.App
	key  string
	mu   sync.Mutex
	last []byte
}

func newSendRig(t *testing.T, engine *pii.Engine) *sendRig {
	t.Helper()
	rig := &sendRig{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream body: %v", err)
		}
		rig.mu.Lock()
		rig.last = b
		rig.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c","choices":[]}`)
	}))
	t.Cleanup(upstream.Close)

	reg := &Registry{models: map[string]*Model{
		"ext-model":    {Name: "ext-model", Provider: "openai", BaseURL: upstream.URL, APIKey: "k"},
		"native-model": {Name: "native-model", Provider: "anthropic", BaseURL: upstream.URL, APIKey: "k"},
	}, aliases: map[string]string{}}
	reg.rebuildSorted()
	h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.PIIEngine = engine

	var terms []piipolicy.Term
	for _, p := range policyTermList {
		terms = append(terms, piipolicy.Term{Term: p.term, Type: p.typ})
	}
	policies := NewPIIPolicyCache(globalPolicy(true))
	policies.Load([]piipolicy.Entry{entry("o1", "", piipolicy.Policy{Enabled: policyBoolPtr(true), AlwaysMask: terms}, 1)})
	h.PIIPolicies = policies
	h.License = proLicense()

	keys := cache.New[string, auth.KeyInfo]()
	raw, err := keygen.Generate(keygen.KeyTypeUser)
	if err != nil {
		t.Fatal(err)
	}
	keys.Set(keygen.Hash(raw, policyHMACSecret), auth.KeyInfo{ID: "k1", KeyType: keygen.KeyTypeUser, OrgID: "o1", Role: auth.RoleMember})
	rig.key = raw
	rig.app = fiber.New()
	rig.app.Use(auth.Middleware(keys, policyHMACSecret))
	rig.app.All("/v1/*", h.Handle)
	return rig
}

func propertyDetectors(t *testing.T) []pii.Detector {
	t.Helper()
	rules, err := pii.NewRulesDetector(pii.RulesOptions{Checksums: true, GermanIDs: true, IPAddresses: true})
	if err != nil {
		t.Fatal(err)
	}
	names, err := pii.NewNameDetector(nil)
	if err != nil {
		t.Fatal(err)
	}
	return []pii.Detector{rules, names}
}

// send returns the status and the body the provider received, nil when none.
func (rig *sendRig) send(t *testing.T, p position, text string, ascii bool) (int, []byte, []byte) {
	t.Helper()
	model := "ext-model"
	if strings.HasPrefix(p.name, "messages") {
		model = "native-model"
	}
	body := marshalString(p.build(model, text))
	if ascii {
		body = asciiJSON(body)
	}
	rig.mu.Lock()
	rig.last = nil
	rig.mu.Unlock()
	req := httptest.NewRequest(http.MethodPost, p.path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+rig.key)
	resp, err := rig.app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return resp.StatusCode, []byte(body), rig.last
}

// unescapeOnce removes one level of escaping wherever a sequence stands.
var escapeSeqRe = regexp.MustCompile(`\\(?:u[dD][89abAB][0-9a-fA-F]{2}\\u[dD][c-fC-F][0-9a-fA-F]{2}|u[0-9a-fA-F]{4}|["\\/bfnrt])`)

func unescapeOnce(s string) string {
	return escapeSeqRe.ReplaceAllStringFunc(s, func(m string) string {
		switch m[1] {
		case 'n':
			return "\n"
		case 't':
			return "\t"
		case 'r':
			return "\r"
		case 'b':
			return "\b"
		case 'f':
			return "\f"
		case 'u':
			hi, err := strconv.ParseUint(m[2:6], 16, 16)
			if err != nil {
				return m
			}
			if len(m) == 12 {
				lo, err := strconv.ParseUint(m[8:], 16, 16)
				if err != nil {
					return m
				}
				return string(utf16.DecodeRune(rune(hi), rune(lo)))
			}
			return string(rune(hi))
		}
		return m[1:]
	})
}

func decodeAll(s string) []string {
	out := []string{s}
	for range 12 {
		next := unescapeOnce(s)
		if next == s {
			break
		}
		s = next
		out = append(out, s)
	}
	return out
}

// spellings returns every spelling in which the provider can read body: raw,
// every decoded JSON string and every level of unescaping of both.
func spellings(t *testing.T, body []byte) []string {
	t.Helper()
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("provider body is not valid JSON: %v\n%s", err, body)
	}
	leaves := []string{string(body)}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			leaves = append(leaves, x)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for k, e := range x {
				leaves = append(leaves, k)
				walk(e)
			}
		}
	}
	walk(doc)
	var out []string
	for _, l := range leaves {
		for _, d := range decodeAll(l) {
			out = append(out, anyPseudonymRe.ReplaceAllString(d, "\x00"))
		}
	}
	return out
}

func containsAny(list []string, frag string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.Contains(s, frag) })
}

// fragments are the pieces of a value that must not reach the provider: the
// value and every run of six characters of it.
func fragments(value string) []string {
	out := []string{value}
	runes := []rune(value)
	for i := 0; i+6 <= len(runes); i++ {
		out = append(out, string(runes[i:i+6]))
	}
	return out
}

// acceptedOnlyByScanner reports whether text, or a string inside it, starts like
// a JSON document, is not one, and is still taken for one by the scanner. The
// native walkers refuse such a request.
func acceptedOnlyByScanner(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || !strings.ContainsRune("{[\"", rune(trimmed[0])) {
		return false
	}
	var doc any
	if json.Unmarshal([]byte(trimmed), &doc) != nil {
		return jsonx.Valid([]byte(trimmed))
	}
	var walk func(v any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case string:
			return acceptedOnlyByScanner(x)
		case []any:
			return slices.ContainsFunc(x, walk)
		case map[string]any:
			for _, e := range x {
				if walk(e) {
					return true
				}
			}
		}
		return false
	}
	return walk(doc)
}

// sameOutside checks that got is sent with stretches replaced by pseudonyms and
// nothing else changed. It returns what was replaced.
func sameOutside(sent, got string) (replaced []string, ok bool) {
	if sent == got {
		return nil, true
	}
	var a, b any
	if json.Valid([]byte(sent)) && len(sent) > 0 && strings.ContainsRune("{[\"", rune(strings.TrimSpace(sent)[0])) {
		if json.Unmarshal([]byte(sent), &a) != nil {
			return nil, false
		}
		// A number replaced inside a serialized document leaves it invalid;
		// it is then compared as text.
		if json.Unmarshal([]byte(got), &b) == nil {
			return sameValue(a, b)
		}
	}
	segments := anyPseudonymRe.Split(got, -1)
	if len(segments) == 1 {
		return nil, false
	}
	if !strings.HasPrefix(sent, segments[0]) || !strings.HasSuffix(sent, segments[len(segments)-1]) {
		return nil, false
	}
	cursor := len(segments[0])
	for i := 1; i < len(segments); i++ {
		at := len(sent) - len(segments[i])
		if i < len(segments)-1 {
			k := strings.Index(sent[min(cursor+1, len(sent)):], segments[i])
			if k < 0 {
				return nil, false
			}
			at = cursor + 1 + k
		}
		if at < cursor {
			return nil, false
		}
		replaced = append(replaced, sent[cursor:at])
		cursor = at + len(segments[i])
	}
	return replaced, true
}

func sameValue(a, b any) (replaced []string, ok bool) {
	switch x := a.(type) {
	case string:
		y, isString := b.(string)
		if !isString {
			return nil, false
		}
		return sameOutside(x, y)
	case []any:
		y, isArray := b.([]any)
		if !isArray || len(x) != len(y) {
			return nil, false
		}
		for i := range x {
			r, ok := sameValue(x[i], y[i])
			if !ok {
				return nil, false
			}
			replaced = append(replaced, r...)
		}
		return replaced, true
	case map[string]any:
		y, isObject := b.(map[string]any)
		if !isObject || len(x) != len(y) {
			return nil, false
		}
		for k := range x {
			if _, there := y[k]; !there {
				return nil, false
			}
			r, ok := sameValue(x[k], y[k])
			if !ok {
				return nil, false
			}
			replaced = append(replaced, r...)
		}
		return replaced, true
	}
	return nil, a == b
}

// findings collects the failures of a run, one example per group.
type findings struct {
	count   map[string]int
	example map[string]string
}

func (f *findings) add(group, example string) {
	if f.count == nil {
		f.count, f.example = map[string]int{}, map[string]string{}
	}
	f.count[group]++
	if old, ok := f.example[group]; !ok || len(example) < len(old) {
		f.example[group] = example
	}
}

func (f *findings) report(t *testing.T, limit int) {
	t.Helper()
	groups := make([]string, 0, len(f.count))
	for g := range f.count {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	for i, g := range groups {
		if i == limit {
			t.Errorf("%d further groups", len(groups)-limit)
			return
		}
		t.Errorf("%s (%d times)\n    %s", g, f.count[g], f.example[g])
	}
}

// shortCued reports whether a value may depend on a cue word shorter than five
// characters, which only counts when it stands as a word of its own. A +1
// number followed by a slash is found as a North American number only.
func shortCued(s sample) bool {
	switch s.kind {
	case "AT_SVNR", "DE_BSNR", "DE_LANR", "DE_PLZ", "PHONE_US":
		return true
	}
	return strings.HasPrefix(s.value, "+1 ")
}

type tally struct{ cases, detected, partly, notPlain int }

func TestTextPositions_Property(t *testing.T) {
	t.Parallel()

	rounds := propertyEnv(t, "PII_PROPERTY_ROUNDS", 450)
	seed := uint64(propertyEnv(t, "PII_PROPERTY_SEED", 20261224))
	r := rand.New(rand.NewPCG(seed, 1))
	rig := newSendRig(t, pii.NewEngine(piiTestSecret, propertyDetectors(t)))
	all := positions()

	var found findings
	byKind := map[string]*tally{}
	byPosition := map[string]int{}
	total := tally{}
	refusedKnown := 0
	glued := map[string]int{}
	gluedExample := map[string]string{}
	for round := range rounds {
		p := all[round%len(all)]
		c := newPlainCase(r)
		byPosition[p.name]++

		plain := c.text(asIs)
		status, _, plainOut := rig.send(t, p, plain, false)
		if status == http.StatusUnprocessableEntity && acceptedOnlyByScanner(plain) {
			refusedKnown++
			continue
		}
		if status != http.StatusOK || plainOut == nil {
			found.add(fmt.Sprintf("plain request refused: %s status %d", p.name, status), fmt.Sprintf("seed=%d round=%d text=%q", seed, round, plain))
			continue
		}
		plainSpellings := spellings(t, plainOut)

		levels := r.IntN(4)
		share := []float64{0, 0, 0.2, 1}[r.IntN(4)]
		escaped := c.text(func(v string) string {
			if share == 0 {
				return v
			}
			return spellEscaped(r, v, share)
		})
		escaped = serialize(r, escaped, levels)
		if r.IntN(2) == 0 {
			escaped = embed(r, escaped)
		}
		ascii := r.IntN(4) == 0
		info := fmt.Sprintf("seed=%d round=%d pos=%s levels=%d share=%v ascii=%v\n    text=%q\n    plain=%q", seed, round, p.name, levels, share, ascii, escaped, plain)

		status, sent, got := rig.send(t, p, escaped, ascii)
		if status == http.StatusUnprocessableEntity && acceptedOnlyByScanner(escaped) {
			refusedKnown++
			continue
		}
		if status != http.StatusOK || got == nil {
			found.add(fmt.Sprintf("refused: %s status %d", p.name, status), info)
			continue
		}
		if !json.Valid(got) {
			found.add("provider body is not valid JSON: "+p.name, info+fmt.Sprintf("\n    got=%s", got))
			continue
		}
		gotSpellings := spellings(t, got)

		leaked := false
		var decodedSpellings []string
		for _, s := range c.values {
			k := byKind[s.kind]
			if k == nil {
				k = &tally{}
				byKind[s.kind] = k
			}
			k.cases++
			total.cases++
			if containsAny(plainSpellings, s.value) {
				k.notPlain++
				total.notPlain++
				continue
			}
			must := slices.DeleteFunc(fragments(s.value), func(f string) bool { return containsAny(plainSpellings, f) })
			if len(must) < len(fragments(s.value)) {
				k.partly++
				total.partly++
			}
			k.detected++
			total.detected++
			for _, f := range must {
				if containsAny(gotSpellings, f) {
					leaked = true
					if decodedSpellings == nil {
						views := decodeAll(escaped)
						_, _, out := rig.send(t, p, views[len(views)-1], false)
						decodedSpellings = spellings(t, out)
					}
					if shortCued(s) && containsAny(decodedSpellings, s.value) {
						// The recognizer does not see the value with the
						// serialization around it either, with every escape
						// removed: a cue word glued to punctuation.
						glued[s.kind]++
						if old := gluedExample[s.kind]; old == "" || len(info) < len(old) {
							gluedExample[s.kind] = info
						}
						break
					}
					found.add(fmt.Sprintf("LEAK %s levels=%d spelled=%v", s.kind, levels, share > 0),
						info+fmt.Sprintf("\n    piece=%q\n    got=%s", f, got))
					break
				}
			}
		}

		var a, b any
		if json.Unmarshal(sent, &a) != nil || json.Unmarshal(got, &b) != nil {
			t.Fatalf("decode: %s", info)
		}
		replaced, ok := sameValue(a, b)
		if !ok {
			found.add("changed outside the replaced values: "+p.name, info+fmt.Sprintf("\n    got=%s", got))
			continue
		}
		if leaked {
			continue
		}
		var plainReplaced []string
		var pa, pb any
		_, plainSent, _ := rig.send(t, p, plain, false)
		if json.Unmarshal(plainSent, &pa) == nil && json.Unmarshal(plainOut, &pb) == nil {
			plainReplaced, _ = sameValue(pa, pb)
		}
		for _, gap := range replaced {
			decoded := decodeAll(gap)
			fits := slices.ContainsFunc(decoded, func(d string) bool {
				return slices.ContainsFunc(c.values, func(s sample) bool { return strings.Contains(s.value, d) }) ||
					slices.Contains(plainReplaced, d)
			})
			if !fits {
				found.add("more replaced than in plain text: "+c.values[0].kind, info+fmt.Sprintf("\n    replaced=%q plain replaced=%q", gap, plainReplaced))
			}
		}
	}

	kinds := make([]string, 0, len(byKind))
	for k := range byKind {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		v := byKind[k]
		t.Logf("%-20s values=%d detected=%d (partly %d) not-in-plain=%d", k, v.cases, v.detected, v.partly, v.notPlain)
	}
	t.Logf("seed=%d requests=%d positions=%d values=%d detected=%d partly=%d not-in-plain=%d",
		seed, rounds, len(byPosition), total.cases, total.detected, total.partly, total.notPlain)
	if total.detected*4 < total.cases*3 {
		t.Errorf("only %d of %d values detected in plain text, the test proves too little", total.detected, total.cases)
	}
	t.Logf("not found with the serialization around it, also fully decoded: %v", glued)
	for kind, example := range gluedExample {
		t.Logf("%s\n    %s", kind, example)
	}
	t.Logf("requests refused because the scanner takes invalid JSON for a document: %d", refusedKnown)
	found.report(t, propertyEnv(t, "PII_PROPERTY_GROUPS", 40))
}
