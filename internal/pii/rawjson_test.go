package pii

import (
	"bytes"
	stdjson "encoding/json"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// rawJSONSeeds cover the places where reading a document in place could differ
// from decoding it: escapes, unsafe characters, invalid UTF-8, repeated names,
// whitespace and nesting.
var rawJSONSeeds = []string{
	`{}`,
	` { "b" : [ 1 , 2.50E+1 , true , null ] , "a" : { } } `,
	`{"z":1,"a":"<b>&amp;","k<":"x\u2028y","é":["😀","\ud800","\/\"\\"]}`,
	"{\"a\":\"\u2028\u2029<>&\",\"\u2028\":[ \"\xff\" , \"\xed\xa0\x80\" ],\"\xfe\":1}",
	`{"a":1,"a":2,"\u0061":3,"b":{"c":[],"c":{}}}`,
	`{"":"","\n":"\t","a b":[[[{"d":1e999999}]]]}`,
	"\n\t{\"model\":\"m\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}\r\n",
	`[1,2]`,
	`null`,
	`{"a":[1,{"b":"\x"}],"c":"` + strings.Repeat("y", 100) + `"}`,
	`{"a":[-1e999999,{"b":1e309}]}`,
	`{"a":"\x"}`,
	`{"a":[1,]}`,
	"{\"a\":\"\x01\"}",
}

// numberBeyondFloat64 reports whether body holds a number that no float64 can
// take.
func numberBeyondFloat64(body []byte) bool {
	var decoded any
	var mismatch *stdjson.UnmarshalTypeError
	return errors.As(stdjson.Unmarshal(body, &decoded), &mismatch) && strings.HasPrefix(mismatch.Value, "number")
}

// referenceDecode decodes body with the decoder the reader is compared with.
// panicked reports that it did not survive it: that of arm64 does not for some
// documents with invalid UTF-8.
func referenceDecode(body []byte, into any) (panicked bool, err error) {
	defer func() {
		if recover() != nil {
			panicked = true
		}
	}()
	return false, jsonx.Unmarshal(body, into)
}

// checkRawJSON compares the in-place reader with decoding body into maps and
// slices and encoding those again. Both must accept the same objects, except
// for the differences named here.
func checkRawJSON(t *testing.T, body []byte) {
	t.Helper()
	root, ok := requestDocument(body)
	var decoded map[string]jsonx.RawMessage
	panicked, err := referenceDecode(body, &decoded)
	if panicked {
		// There is nothing to compare with. The reader has read the body.
		return
	}
	old := err == nil && decoded != nil
	isObject := ok && root[0] == '{'
	switch {
	case old && !isObject:
		// The decoder of amd64 passes some invalid escapes in nested strings
		// of longer documents, and one level of nesting more than maxNesting
		// when an array is the innermost value. The reader is stricter.
		if _, depth := measure(body); stdjson.Valid(body) && depth <= maxNesting {
			t.Fatalf("rejected a body the decoder accepts: %q", body)
		}
	case !old && isObject:
		// The decoder of arm64 rejects a number beyond float64 wherever it
		// is. That of amd64 passes it on unread, and so does the reader, on
		// every architecture.
		if !numberBeyondFloat64(body) {
			t.Fatalf("accepted a body the decoder rejects: %q", body)
		}
	case old:
		checkRawValue(t, root)
	}
}

// checkRawValue compares the reading and rewriting of one value and of
// everything inside it.
func checkRawValue(t *testing.T, raw jsonx.RawMessage) {
	t.Helper()
	var text string
	textErr := jsonx.Unmarshal(raw, &text)
	got, ok := decodeString(raw)
	if ok != (textErr == nil) || got != text {
		t.Fatalf("decodeString(%q) = %q, %v; decoder: %q, %v", raw, got, ok, text, textErr)
	}
	switch {
	case len(raw) > 0 && raw[0] == '{':
		var want map[string]jsonx.RawMessage
		if err := jsonx.Unmarshal(raw, &want); err != nil {
			return
		}
		obj, ok := asObject(raw)
		if !ok {
			t.Fatalf("asObject(%q) failed", raw)
		}
		if len(obj.members) != len(want) {
			t.Fatalf("asObject(%q): %d members, want %d", raw, len(obj.members), len(want))
		}
		for name, value := range want {
			read, found := obj.get(name)
			if !found || !bytes.Equal(read, value) {
				t.Fatalf("member %q of %q = %q, want %q", name, raw, read, value)
			}
			checkRawValue(t, read)
		}
		checkEncoded(t, raw, obj, want)
		want["added<"] = jsonx.RawMessage(`"<v>"`)
		obj.set("added<", jsonx.RawMessage(`"<v>"`))
		checkEncoded(t, raw, obj, want)
	case isArray(raw):
		var want []jsonx.RawMessage
		if err := jsonx.Unmarshal(raw, &want); err != nil {
			return
		}
		same, changed, err := rewriteArray(raw, func(e jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
			checkRawValue(t, e)
			return e, false, nil
		})
		if err != nil || changed || !bytes.Equal(same, raw) {
			t.Fatalf("unchanged array %q became %q (%v)", raw, same, err)
		}
		// Replace every other element.
		n := 0
		out, changed, err := rewriteArray(raw, func(jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
			n++
			return jsonx.RawMessage(`"<r>"`), n%2 == 1, nil
		})
		if err != nil || n != len(want) || changed != (n > 0) {
			t.Fatalf("rewriteArray(%q): %d elements, want %d (%v)", raw, n, len(want), err)
		}
		if !changed {
			return
		}
		for i := 0; i < len(want); i += 2 {
			want[i] = jsonx.RawMessage(`"<r>"`)
		}
		encoded, err := jsonx.Marshal(want)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		// The encoder of the whole document compacts the array once more.
		if got := appendCompact(nil, out); !bytes.Equal(got, encoded) {
			t.Fatalf("rewritten %q = %q, want %q", raw, got, encoded)
		}
	}
}

func checkEncoded(t *testing.T, raw jsonx.RawMessage, obj *jsonObject, want map[string]jsonx.RawMessage) {
	t.Helper()
	encoded, err := jsonx.Marshal(want)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got, err := obj.encode()
	if err != nil || !bytes.Equal(got, encoded) {
		t.Fatalf("encode(%q) = %q (%v), want %q", raw, got, err, encoded)
	}
}

func TestRawJSONMatchesDecoder(t *testing.T) {
	t.Parallel()
	const alphabet = "{}[]\",:\\ \n\x00\x01\xff\xc3\xe2\x80\xa8<>&u0123456789-+.eEtfnad"
	rng := rand.New(rand.NewPCG(1, 2))
	for _, seed := range rawJSONSeeds {
		checkRawJSON(t, []byte(seed))
	}
	for range 2000 {
		body := []byte(rawJSONSeeds[rng.IntN(len(rawJSONSeeds))])
		if rng.IntN(2) == 0 {
			other := rawJSONSeeds[rng.IntN(len(rawJSONSeeds))]
			body = []byte(`{"x":` + other + `,"y":[` + string(body) + `,` + other + `]}`)
		}
		for n := rng.IntN(4); n > 0 && len(body) > 0; n-- {
			i := rng.IntN(len(body))
			c := alphabet[rng.IntN(len(alphabet))]
			switch rng.IntN(3) {
			case 0:
				body[i] = c
			case 1:
				body = append(body[:i], append([]byte{c}, body[i:]...)...)
			case 2:
				body = append(body[:i], body[i+1:]...)
			}
		}
		checkRawJSON(t, body)
	}
}

func FuzzRawJSON(f *testing.F) {
	for _, seed := range rawJSONSeeds {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		// The decoder that serves as reference recurses once per level.
		if bytes.Count(body, []byte("["))+bytes.Count(body, []byte("{")) > 1000 {
			return
		}
		checkRawJSON(t, body)
	})
}

// TestLargeArrayIsNotDecoded guards that the walk does not allocate per array
// element.
func TestLargeArrayIsNotDecoded(t *testing.T) {
	const elements = 100_000
	list := func(elem string) string {
		return "[" + strings.Repeat(elem+",", elements-1) + elem + "]"
	}
	rules, err := NewRulesDetector(RulesOptions{Checksums: true})
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine([]byte("0123456789abcdef0123456789abcdef"), []Detector{rules})
	for name, tc := range map[string]struct {
		shape Shape
		body  string
	}{
		"chat extension field":     {ShapeOpenAI, `{"user":"a@example.com","x":` + list("0") + `}`},
		"chat nested arrays":       {ShapeOpenAI, `{"user":"a@example.com","x":` + list("[]") + `}`},
		"messages extension field": {ShapeMessages, `{"messages":[],"x":` + list("0") + `}`},
		"responses empty list":     {ShapeResponses, `{"input":"a@example.com","x":` + list("[]") + `}`},
	} {
		body := []byte(tc.body)
		found, err := Inspect(tc.shape, body)
		if err != nil {
			t.Fatalf("%s: inspect: %v", name, err)
		}
		allocs := testing.AllocsPerRun(1, func() {
			if _, err := engine.NewFilter("org").AnonymizeInspected(t.Context(), found, body); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		})
		if allocs > elements/10 {
			t.Errorf("%s: %.0f allocations for %d elements", name, allocs, elements)
		}
	}
}
