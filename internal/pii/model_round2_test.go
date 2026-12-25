package pii

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/pii/ner"
)

func anonWithModel(t *testing.T, m *fakeModel, body string) (string, error) {
	t.Helper()
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	out, err := f.AnonymizeJSONContext(context.Background(), []byte(body))
	return string(out), err
}

// Item 1: chat fields the walker skipped.
func TestChat_RefusalCustomToolCallAndUnknownFieldsAreScanned(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"refusal":           `{"model":"m","messages":[{"role":"assistant","content":null,"refusal":"Ich sende an %s nichts"}]}`,
		"custom input":      `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"custom","custom":{"name":"note","input":"mail %s"}}]}]}`,
		"reasoning content": `{"model":"m","messages":[{"role":"assistant","content":"x","reasoning_content":"Kunde %s"}]}`,
		"annotations":       `{"model":"m","messages":[{"role":"assistant","content":"x","annotations":[{"type":"url_citation","url_citation":{"title":"%s"}}]}]}`,
		"audio transcript":  `{"model":"m","messages":[{"role":"assistant","content":"x","audio":{"id":"a1","transcript":"%s"}}]}`,
		"tool call extra":   `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"},"note":"%s"}]}]}`,
		"custom extra key":  `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"custom","custom":{"name":"n","input":"i","hint":"%s"}}]}]}`,
	}
	for name, tpl := range cases {
		t.Run(name+" rules", func(t *testing.T) {
			t.Parallel()
			body := fmt.Sprintf(tpl, "max.mustermann@example.com")
			out, err := newTestFilter(t).AnonymizeJSON([]byte(body))
			if err != nil {
				t.Fatalf("AnonymizeJSON: %v", err)
			}
			if strings.Contains(string(out), "mustermann") {
				t.Errorf("SECURITY: email survived: %s", out)
			}
		})
		t.Run(name+" model", func(t *testing.T) {
			t.Parallel()
			m := &fakeModel{rules: []rule{{"Frieda Quast", "NAME", 0.95}}}
			out, err := anonWithModel(t, m, fmt.Sprintf(tpl, "Frieda Quast"))
			if err != nil {
				t.Fatalf("anonymize: %v", err)
			}
			if strings.Contains(out, "Quast") {
				t.Errorf("SECURITY: name survived: %s", out)
			}
		})
	}
}

func TestChat_CustomToolNameKeepsFunctionNamePolicy(t *testing.T) {
	t.Parallel()
	body := `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"custom","custom":{"name":"bad name!","input":"x"}}]}]}`
	if _, err := newTestFilter(t).AnonymizeJSON([]byte(body)); err == nil {
		t.Error("a custom tool name outside the charset was forwarded")
	}
	ok := `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"custom","custom":{"name":"note_taker","input":"x"}}]}]}`
	out, err := newTestFilter(t).AnonymizeJSON([]byte(ok))
	if err != nil || !strings.Contains(string(out), `"note_taker"`) {
		t.Errorf("valid custom tool call: %s, %v", out, err)
	}
}

// Item 2: signed text goes to the model, a hit rejects.
func TestNative_SignedReasoningIsCheckedByTheModel(t *testing.T) {
	t.Parallel()
	rules := []rule{{"Frieda Quast", "NAME", 0.95}}
	tests := []struct {
		name, body string
		format     NativeFormat
		wantErr    bool
	}{
		{"thinking with a name", `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","thinking":"Frieda Quast schreibt","signature":"s"}]}]}`, NativeMessages, true},
		{"thinking without a name", `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","thinking":"nothing here","signature":"s"}]}]}`, NativeMessages, false},
		{"reasoning summary with a name", `{"model":"m","input":[{"type":"reasoning","id":"r","summary":[{"type":"summary_text","text":"Frieda Quast schreibt"}]}]}`, NativeResponses, true},
		{"reasoning content with a name", `{"model":"m","input":[{"type":"reasoning","id":"r","content":[{"type":"reasoning_text","text":"Frieda Quast"}]}]}`, NativeResponses, true},
		{"reasoning without a name", `{"model":"m","input":[{"type":"reasoning","id":"r","summary":[{"type":"summary_text","text":"plan"}]}]}`, NativeResponses, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := &fakeModel{rules: rules}
			f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
			_, err := f.AnonymizeNativeContext(context.Background(), tc.format, []byte(tc.body))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			sent := strings.Join(m.sentTexts(), "|")
			if !strings.Contains(sent, "plan") && !strings.Contains(sent, "nothing here") && !strings.Contains(sent, "Frieda") {
				t.Errorf("the signed text never reached the model: %q", sent)
			}
		})
	}
}

func TestNative_SignedReasoningAfterFilterAndPrecedence(t *testing.T) {
	t.Parallel()
	// A common word below the score is dropped by the filter: no rejection.
	opts := ModelOptions{Lexicon: commonWordLexicon(t), CommonWordMinScore: 0.9}
	m := &fakeModel{rules: []rule{{"Hoffnung", "NAME", 0.6}}}
	f := modelEngine(t, m, opts).NewFilter("org")
	body := `{"model":"m","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"Die Hoffnung stirbt zuletzt","signature":"s"}]}]}`
	if _, err := f.AnonymizeNativeContext(context.Background(), NativeMessages, []byte(body)); err != nil {
		t.Errorf("a filtered model hit rejected the request: %v", err)
	}
	// A model span that overlaps only a structured identifier is not a model hit.
	m2 := &fakeModel{rules: []rule{{"anna@example.com", "NAME", 0.99}}}
	f2 := modelEngine(t, m2, ModelOptions{}).NewFilter("org")
	body2 := `{"model":"m","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"mail anna@example.com","signature":"s"}]}]}`
	_, err := f2.AnonymizeNativeContext(context.Background(), NativeMessages, []byte(body2))
	if err == nil {
		t.Error("the structured identifier in the thinking text was forwarded")
	}
}

// Item 3: object keys in native tool payloads.
func TestNative_KeysGoToTheModel(t *testing.T) {
	t.Parallel()
	rules := []rule{{"Frieda Quast", "NAME", 0.95}}
	bodies := map[string]struct {
		format NativeFormat
		body   string
	}{
		"tool_use input key":         {NativeMessages, `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"x","input":{"Frieda Quast":"v"}}]}]}`},
		"tool_result content key":    {NativeMessages, `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"{\"Frieda Quast\":1}"}]}]}`},
		"function_call_output key":   {NativeResponses, `{"model":"m","input":[{"type":"function_call_output","call_id":"c","output":"{\"Frieda Quast\":1}"}]}`},
		"function_call arguments":    {NativeResponses, `{"model":"m","input":[{"type":"function_call","call_id":"c","name":"f","arguments":"{\"Frieda Quast\":1}"}]}`},
		"nested key in a tool input": {NativeMessages, `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"x","input":{"a":{"Frieda Quast":[1]}}}]}]}`},
	}
	for name, tc := range bodies {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := &fakeModel{rules: rules}
			f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
			if _, err := f.AnonymizeNativeContext(context.Background(), tc.format, []byte(tc.body)); err == nil {
				t.Error("SECURITY: a name in an object key was forwarded")
			}
		})
	}
	m := &fakeModel{rules: rules}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	ok := `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"x","input":{"city":"v"}}]}]}`
	if _, err := f.AnonymizeNativeContext(context.Background(), NativeMessages, []byte(ok)); err != nil {
		t.Errorf("harmless keys rejected: %v", err)
	}
}

// Item 4: the helper must be up even when nothing is worth sending.
func TestModel_UnavailableEvenWithoutWorthyTexts(t *testing.T) {
	t.Parallel()
	m := &fakeModel{err: ErrDetectorUnavailable}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	_, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, "王"))
	if !errors.Is(err, ErrDetectorUnavailable) {
		t.Errorf("err = %v, want ErrDetectorUnavailable", err)
	}
	if len(m.calls) != 1 || len(m.calls[0]) != 0 {
		t.Errorf("calls = %v, want one availability call without texts", m.calls)
	}
	m2 := &fakeModel{err: ErrDetectorUnavailable}
	f2 := modelEngine(t, m2, ModelOptions{}).NewFilter("org")
	if _, err := f2.AnonymizeNativeContext(context.Background(), NativeResponses, []byte(`{"model":"m","input":"123"}`)); !errors.Is(err, ErrDetectorUnavailable) {
		t.Errorf("native err = %v", err)
	}
}

// Item 8: propagated names go through the precedence step.
func TestModel_PropagatedNameDoesNotTakeTheEmailType(t *testing.T) {
	t.Parallel()
	m := &fakeModel{}
	m.mutate = func(texts []string, _ [][]ner.Span) [][]ner.Span {
		out := make([][]ner.Span, len(texts))
		out[0] = []ner.Span{{Start: strings.Index(texts[0], "Friedhelm Quast"), End: strings.Index(texts[0], "Friedhelm Quast") + len("Friedhelm Quast"), Type: "NAME", Score: 0.95}}
		return out
	}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	body := chatJSON(t, "Ich heisse Friedhelm Quast.", "Schreib an Friedhelm Quast@y.io bitte")
	out, err := f.AnonymizeJSONContext(context.Background(), body)
	if err != nil {
		t.Fatal(err)
	}
	got := chatContents(t, out)
	if !strings.Contains(got[1], "PII_EM_") || strings.Contains(got[1], "y.io") || strings.Contains(got[1], "Friedhelm") {
		t.Errorf("email lost its type or leaked: %q", got[1])
	}
	if restored := chatContents(t, f.Restore(out)); restored[1] != "Schreib an Friedhelm Quast@y.io bitte" {
		t.Errorf("restore = %q", restored[1])
	}
}

// Item 9: combining marks are part of the word.
func TestModel_TrimKeepsCombiningMarks(t *testing.T) {
	t.Parallel()
	text := "José kommt"
	f := &Filter{detectors: nil, modelOpts: ModelOptions{}}
	got, err := f.refine(text, []ner.Span{{Start: 0, End: 6, Type: "NAME", Score: 0.9}})
	if err != nil || len(got) != 1 || got[0].Start != 0 || got[0].End != 6 {
		t.Errorf("refine = %+v, %v; the mark was cut", got, err)
	}
	if sp, ok := trimSpan(text, Span{Start: 0, End: 6, Type: "NAME"}); !ok || sp.End != 6 {
		t.Errorf("trimSpan = %+v", sp)
	}
	lead := "́x"
	if sp, ok := trimSpan(lead, Span{Start: 0, End: len(lead)}); !ok || sp.Start != 0 {
		t.Errorf("a leading mark was cut: %+v", sp)
	}
}

// Item 16: neighbor evidence at the end of the text.
func TestModel_NeighborEvidenceAtTextEnd(t *testing.T) {
	t.Parallel()
	opts := ModelOptions{Lexicon: commonWordLexicon(t), CommonWordMinScore: 0.9}
	f := &Filter{modelOpts: opts}
	text := "Wir treffen Karl Bauer"
	ev := &evidence{f: f, text: text}
	start := strings.Index(text, "Bauer")
	if !ev.neighborEvidence(ner.Span{Start: start, End: len(text), Type: "NAME"}) {
		t.Error("the given name before the span was not found")
	}
	ev2 := &evidence{f: f, text: "Bauer"}
	if ev2.neighborEvidence(ner.Span{Start: 0, End: 5, Type: "NAME"}) {
		t.Error("evidence from nowhere")
	}
}

// Item 17: no duplicate spans from propagation.
func TestModel_PropagationAddsNoDuplicateSpans(t *testing.T) {
	t.Parallel()
	m := &fakeModel{rules: []rule{{"Friedhelm Quast", "NAME", 0.95}}}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	md, err := f.modelSpans(context.Background(), f.detectors, []string{"Friedhelm Quast ruft an", "Danke Friedhelm Quast, alles gut"})
	if err != nil {
		t.Fatal(err)
	}
	for text, spans := range md.byText {
		seen := map[Span]bool{}
		for _, s := range spans {
			if seen[s] {
				t.Errorf("%q: duplicate span %+v", text, s)
			}
			seen[s] = true
		}
		if len(spans) != 1 {
			t.Errorf("%q: %d spans, want 1", text, len(spans))
		}
	}
}

// Item 18: ADDRESS has its own code and hint entry.
func TestAddressTypeCode(t *testing.T) {
	t.Parallel()
	if got := typeAbbrev("ADDRESS"); got != "AD" {
		t.Errorf("typeAbbrev(ADDRESS) = %q", got)
	}
	found := false
	for _, c := range hintCodes {
		if c.typ == "ADDRESS" {
			found = true
		}
	}
	if !found {
		t.Error("ADDRESS is missing from the hint table")
	}
}
