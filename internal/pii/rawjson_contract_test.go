package pii

import (
	"bytes"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// The tests here hold what the in-place reader must keep to, through the entry
// points of a filter where there is one.

const contractEmail = "bob@example.com"

func contractEngine(t testing.TB) *Engine {
	t.Helper()
	rules, err := NewRulesDetector(RulesOptions{Checksums: true})
	if err != nil {
		t.Fatal(err)
	}
	return NewEngine([]byte("0123456789abcdef0123456789abcdef"), []Detector{rules})
}

// anonymizeShape anonymizes body in the format of shape with a new filter.
func anonymizeShape(e *Engine, shape Shape, body []byte) ([]byte, error) {
	f := e.NewFilter("org")
	switch shape {
	case ShapeMessages:
		return f.AnonymizeNative(NativeMessages, body)
	case ShapeResponses:
		return f.AnonymizeNative(NativeResponses, body)
	}
	return f.AnonymizeJSON(body)
}

func TestContract_RejectedDocuments(t *testing.T) {
	t.Parallel()
	engine := contractEngine(t)
	const doc = `{"user":"a"}`
	for name, body := range map[string]string{
		"escaped repeated name":        `{"user":"a","us\u0065r":"` + contractEmail + `"}`,
		"escaped repeated nested name": `{"x":{"k":1,"\u006b":"` + contractEmail + `"}}`,
		"byte order mark":              "\ufeff" + doc,
		"trailing text":                doc + "x",
		"trailing object":              doc + "{}",
		"trailing number":              doc + " 1",
		"invalid escape":               `{"x":"\q"}`,
		"control character":            "{\"x\":[\"\x01\"]}",
	} {
		for _, shape := range []Shape{ShapeOpenAI, ShapeMessages, ShapeResponses} {
			if out, err := anonymizeShape(engine, shape, []byte(body)); err == nil {
				t.Errorf("%s, shape %d: accepted as %q", name, shape, out)
			}
		}
	}
}

// A name that differs from a protected one only in case is another field: it
// is scanned like any unknown one.
func TestContract_CaseVariantsAreScanned(t *testing.T) {
	t.Parallel()
	engine := contractEngine(t)
	for _, tc := range []struct {
		shape Shape
		body  string
	}{
		{ShapeOpenAI, `{"Model":"` + contractEmail + `"}`},
		{ShapeOpenAI, `{"Messages":[{"role":"user","content":"` + contractEmail + `"}]}`},
		{ShapeOpenAI, `{"messages":[{"role":"user","Content":"` + contractEmail + `"}]}`},
		{ShapeOpenAI, `{"messages":[{"Role":"` + contractEmail + `"}]}`},
		{ShapeMessages, `{"Model":"` + contractEmail + `"}`},
		{ShapeMessages, `{"System":"` + contractEmail + `"}`},
		{ShapeMessages, `{"messages":[{"role":"user","Content":"` + contractEmail + `"}]}`},
		{ShapeResponses, `{"Model":"` + contractEmail + `"}`},
		{ShapeResponses, `{"Input":"` + contractEmail + `"}`},
	} {
		out, err := anonymizeShape(engine, tc.shape, []byte(tc.body))
		if err != nil {
			t.Errorf("%s: %v", tc.body, err)
		} else if bytes.Contains(out, []byte(contractEmail)) {
			t.Errorf("%s: forwarded %s", tc.body, out)
		}
	}
}

func TestContract_InvalidUTF8NextToEscape(t *testing.T) {
	t.Parallel()
	engine := contractEngine(t)
	for _, shape := range []Shape{ShapeOpenAI, ShapeMessages, ShapeResponses} {
		body := []byte("{\"x\":\"a\xff\\n\xfe\\u0041\xed\xa0\x80 " + contractEmail + "\"}")
		original := bytes.Clone(body)
		out, err := anonymizeShape(engine, shape, body)
		if err != nil {
			t.Fatalf("shape %d: %v", shape, err)
		}
		const want = "{\"x\":\"a\ufffd\\n\ufffdA\ufffd\ufffd\ufffd PII_"
		if !utf8.Valid(out) || !strings.HasPrefix(string(out), want) || bytes.Contains(out, []byte(contractEmail)) {
			t.Errorf("shape %d: forwarded %q", shape, out)
		}
		if !bytes.Equal(body, original) {
			t.Errorf("shape %d: the body was modified", shape)
		}
		untouched := []byte("{\"x\":\"a\xff\\n\"}")
		// With nothing to replace, the text that was read is forwarded.
		if out, err := anonymizeShape(engine, shape, untouched); err != nil || string(out) != "{\"x\":\"a\ufffd\\n\"}" {
			t.Errorf("shape %d: unchanged body became %q (%v)", shape, out, err)
		}
	}
}

func TestContract_DepthLimits(t *testing.T) {
	t.Parallel()
	engine := contractEngine(t)
	nest := func(n int, value string) string {
		return strings.Repeat(`{"a":`, n) + value + strings.Repeat("}", n)
	}
	parameters := func(n int) string {
		return `{"tools":[{"type":"function","function":{"name":"f","parameters":` + nest(n, `"`+contractEmail+`"`) + `}}]}`
	}
	// The root object is one of the levels that Inspect counts.
	extension := func(n int) string { return `{"x":` + nest(n-1, `"`+contractEmail+`"`) + `}` }
	for _, tc := range []struct {
		name     string
		shape    Shape
		body     string
		accepted bool
	}{
		{"parameters at the limit", ShapeOpenAI, parameters(maxScanDepth), true},
		{"parameters beyond it", ShapeOpenAI, parameters(maxScanDepth + 1), false},
		{"chat document at the limit", ShapeOpenAI, extension(maxScanDepth + 1), true},
		{"messages document at the limit", ShapeMessages, extension(maxDocumentDepth), true},
		{"messages document beyond it", ShapeMessages, extension(maxDocumentDepth + 1), false},
		{"responses document at the limit", ShapeResponses, extension(maxDocumentDepth), true},
		{"responses document beyond it", ShapeResponses, extension(maxDocumentDepth + 1), false},
	} {
		out, err := anonymizeShape(engine, tc.shape, []byte(tc.body))
		if (err == nil) != tc.accepted {
			t.Errorf("%s: error %v", tc.name, err)
		}
		if err == nil && bytes.Contains(out, []byte(contractEmail)) {
			t.Errorf("%s: the value was forwarded", tc.name)
		}
	}
}

func TestContract_DocumentNestingLimit(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{{"[", "]"}, {`{"a":`, "}"}} {
		for _, levels := range []int{maxNesting, maxNesting + 1} {
			body := []byte(`{"x":` + strings.Repeat(pair[0], levels-1) + "1" + strings.Repeat(pair[1], levels-1) + "}")
			if _, ok := requestDocument(body); ok != (levels <= maxNesting) {
				t.Errorf("%d levels of %s: accepted = %v", levels, pair[0], ok)
			}
			if _, err := AddSystemHint(HintResponses, body); (err == nil) != (levels <= maxNesting) {
				t.Errorf("%d levels of %s: hint error %v", levels, pair[0], err)
			}
		}
	}
}

// A number beyond float64 is forwarded as it is on every architecture, although
// the decoder of some rejects it.
func TestContract_NumberBeyondFloat64(t *testing.T) {
	t.Parallel()
	engine := contractEngine(t)
	for _, tc := range []struct {
		shape Shape
		body  string
	}{
		{ShapeOpenAI, `{"messages":[{"role":"user","content":"` + contractEmail + `","x":1e999999}],"seed":-1e999999}`},
		{ShapeOpenAI, `{"tools":[{"type":"function","function":{"name":"f","parameters":{"maximum":1e999999}}}],"user":"` + contractEmail + `"}`},
		{ShapeMessages, `{"system":"` + contractEmail + `","messages":[{"role":"user","content":[{"type":"tool_use","id":"i","name":"f","input":{"n":1e999999}}]}]}`},
		{ShapeResponses, `{"input":"` + contractEmail + `","metadata":{"n":1e999999}}`},
	} {
		out, err := anonymizeShape(engine, tc.shape, []byte(tc.body))
		if err != nil {
			t.Errorf("%s: %v", tc.body, err)
		} else if !bytes.Contains(out, []byte("1e999999")) || bytes.Contains(out, []byte(contractEmail)) {
			t.Errorf("%s: forwarded %s", tc.body, out)
		}
	}
	// A bias has to be a number that can be read.
	if _, err := anonymizeShape(engine, ShapeOpenAI, []byte(`{"logit_bias":{"1":1e999999}}`)); err == nil {
		t.Error("accepted a logit_bias beyond float64")
	}
}

func TestContract_SystemHintFollowsInstructions(t *testing.T) {
	t.Parallel()
	for _, first := range []string{
		`{"role":"system","content":"s","x":1e999999}`,
		`{"Role":"system","content":"s"}`,
		`{"r\u006fle":"system","content":"s"}`,
		`{"role":"system","role":null,"content":"s"}`,
	} {
		out, err := AddSystemHint(HintChat, []byte(`{"messages":[`+first+`,{"role":"user","content":"u"}]}`))
		if err != nil {
			t.Fatalf("%s: %v", first, err)
		}
		hint := bytes.Index(out, []byte("Privacy note"))
		if hint < bytes.Index(out, []byte(`"content":"s"`)) || hint > bytes.Index(out, []byte(`"content":"u"`)) {
			t.Errorf("%s: hint not after the instruction: %s", first, out)
		}
	}
}

// Whitespace changes neither what is forwarded from a rewritten body nor the
// bytes of an unchanged one.
func TestContract_Whitespace(t *testing.T) {
	t.Parallel()
	engine := contractEngine(t)
	pad := strings.Repeat(" \n\t\r", 50)
	spread := strings.NewReplacer("{", "{"+pad, "[", "["+pad, ":[", ":"+pad+"[", ",", ","+pad)
	for _, tc := range []struct {
		shape Shape
		body  string
	}{
		{ShapeOpenAI, `{"messages":[{"role":"user","content":"` + contractEmail + `"}],"x":[[{"b":1},{}]]}`},
		{ShapeMessages, `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"` + contractEmail + `"}]}],"x":[[{"b":1},{}]]}`},
		{ShapeResponses, `{"input":"` + contractEmail + `","x":[[{"b":1},{}]]}`},
	} {
		want, err := anonymizeShape(engine, tc.shape, []byte(tc.body))
		if err != nil {
			t.Fatalf("%s: %v", tc.body, err)
		}
		padded := []byte(pad + spread.Replace(tc.body) + pad)
		got, err := anonymizeShape(engine, tc.shape, padded)
		if err != nil || bytes.Contains(got, []byte(contractEmail)) {
			t.Fatalf("shape %d, padded: %q (%v)", tc.shape, got, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("shape %d: padded %s, want %s", tc.shape, got, want)
		}
		unchanged := []byte(pad + `{"x":` + pad + `[1]}` + pad)
		if out, err := anonymizeShape(engine, tc.shape, unchanged); err != nil || !bytes.Equal(out, unchanged) {
			t.Errorf("shape %d: unchanged body became %q (%v)", tc.shape, out, err)
		}
	}
}

// TestContract_NestedPaddingIsReadOnce guards the memory of whitespace under
// many levels. It is not parallel, so that nothing else allocates meanwhile.
func TestContract_NestedPaddingIsReadOnce(t *testing.T) {
	engine := contractEngine(t)
	// Deep enough to matter, and within the depth to which values are scanned.
	const levels = 60
	padding := strings.Repeat(" ", 1<<20)
	for name, pair := range map[string][2]string{
		"arrays":  {"[", "]"},
		"objects": {`{"a":`, "}"},
		"mixed":   {`[{"a":`, "}]"},
	} {
		body := []byte(`{"messages":[],"x":` + strings.Repeat(pair[0], levels) + padding + `"` + contractEmail + `"` +
			padding + strings.Repeat(pair[1], levels) + `}`)
		for _, shape := range []Shape{ShapeOpenAI, ShapeMessages, ShapeResponses} {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			out, err := anonymizeShape(engine, shape, body)
			runtime.ReadMemStats(&after)
			if err != nil || bytes.Contains(out, []byte(contractEmail)) {
				t.Fatalf("%s, shape %d: %v", name, shape, err)
			}
			if used := after.TotalAlloc - before.TotalAlloc; used > 4*uint64(len(body)) {
				t.Errorf("%s, shape %d: %d bytes allocated for a body of %d", name, shape, used, len(body))
			}
		}
	}
}

func TestContract_InspectionOutlivesBody(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"input":[1,2],"a":1,"a":2}`,
		`{"messages":[{"role":"user","content":[{"type":"image_url"}]}]}`,
	} {
		buffer := []byte(body)
		found, err := Inspect(ShapeOpenAI, buffer)
		if err != nil {
			t.Fatal(err)
		}
		for i := range buffer {
			buffer[i] = 'x'
		}
		want, err := Inspect(ShapeOpenAI, []byte(body))
		if err != nil || !reflect.DeepEqual(found, want) {
			t.Errorf("%s: inspection %+v after overwriting, want %+v (%v)", body, found, want, err)
		}
	}
}

func TestContract_AddSeveralMembers(t *testing.T) {
	t.Parallel()
	obj, ok := asObject(jsonx.RawMessage(`{"b":1}`))
	if !ok {
		t.Fatal("not an object")
	}
	for _, m := range [][2]string{{"d", `"d"`}, {"a", `"a"`}, {"", `""`}, {"c", `"c"`}, {"a", `"a2"`}, {"b", "2"}} {
		obj.set(m[0], jsonx.RawMessage(m[1]))
	}
	out, err := obj.encode()
	if want := `{"":"","a":"a2","b":2,"c":"c","d":"d"}`; err != nil || string(out) != want {
		t.Errorf("encode = %s (%v), want %s", out, err, want)
	}
}

func TestContract_RefusedNameAfterHugeNumber(t *testing.T) {
	t.Parallel()
	engine := contractEngine(t)
	for _, tc := range []struct {
		body     string
		position int
		nested   bool
	}{
		{`{"x":1e999999,"y":{"` + contractEmail + `":1}}`, 2, true},
		{`{"x":[1e999999,{"` + contractEmail + `":1}]}`, 1, true},
		{`{"x":1e999999,"` + contractEmail + `":1}`, 2, false},
	} {
		_, err := anonymizeShape(engine, ShapeOpenAI, []byte(tc.body))
		var refused *FieldNameError
		if !errors.As(err, &refused) || refused.Position != tc.position || refused.Nested != tc.nested {
			t.Errorf("%s: error %#v, want position %d, nested %v", tc.body, err, tc.position, tc.nested)
		}
	}
}

// A pseudonym the provider spells with escapes is restored like any other, also
// when it is split across stream events.
func TestContract_RestoreEscapedPseudonym(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", contractEmail)
	escaped := `\u0050` + ps[0][1:]

	out, err := f.RestoreNative([]byte(`{"content":[{"type":"text","text":"` + escaped + `"}]}`))
	if err != nil || !bytes.Contains(out, []byte(contractEmail)) {
		t.Errorf("complete response: %s (%v)", out, err)
	}

	// The cuts fall after the escape, inside the marker and inside the digest.
	for _, cut := range []int{6, 8, len(escaped) - 4} {
		events := messagesTextStream(t, nil)
		deltas := []sseEvent{}
		for _, part := range []string{escaped[:cut], escaped[cut:]} {
			deltas = append(deltas, sseEvent{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + part + `"}}`})
		}
		events = append(events[:3], append(deltas, events[3:]...)...)
		got, terminal, err := feedNative(NewNativeStreamRestorer(f, NativeMessages), events)
		if err != nil || !terminal {
			t.Fatalf("cut %d: terminal=%v err=%v", cut, terminal, err)
		}
		if text := deltaText(t, clientEvents(t, got), "content_block_delta", "delta", "text"); text != contractEmail {
			t.Errorf("cut %d: text = %q", cut, text)
		}
	}
}
