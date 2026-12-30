package jsonx

import (
	"bytes"
	stdjson "encoding/json"
	"math/rand/v2"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/bytedance/sonic/utf8"
)

// atoms are the parts the documents are built of: plain text, escapes, valid
// multi-byte characters and invalid bytes.
var atoms = []string{`a`, `b c`, `\"`, `\\`, `\n`, `\/`, `\u0041`, `\ud800`, `\ud83d\ude00`, "é", "€", "\xff", "\xc3", "\xed\xa0\x80"}

func randomString(r *rand.Rand) string {
	var b strings.Builder
	b.WriteByte('"')
	for range r.IntN(8) {
		b.WriteString(atoms[r.IntN(len(atoms))])
	}
	b.WriteByte('"')
	return b.String()
}

func randomValue(r *rand.Rand, depth int) string {
	kind := r.IntN(4)
	if depth > 2 {
		kind = 0
	}
	switch kind {
	case 1:
		return "{" + randomString(r) + ":" + randomValue(r, depth+1) + "," + randomString(r) + ":" + randomValue(r, depth+1) + "}"
	case 2:
		return "[" + randomValue(r, depth+1) + "," + randomValue(r, depth+1) + "]"
	}
	return randomString(r)
}

// TestUnmarshalMatchesStandardLibrary decodes documents that hold invalid
// UTF-8 into the kinds of targets the code uses.
func TestUnmarshalMatchesStandardLibrary(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 3000 {
		doc := []byte(`{"a":` + randomValue(r, 0) + `,"b":` + randomString(r) + `}`)
		input := string(doc)

		var want any
		if err := stdjson.Unmarshal(doc, &want); err != nil {
			t.Fatalf("%q: %v", doc, err)
		}
		// Raw values are the bytes of the corrected document.
		var wantRaw map[string]RawMessage
		if err := stdjson.Unmarshal([]byte(string([]rune(input))), &wantRaw); err != nil {
			t.Fatalf("%q: %v", doc, err)
		}
		var got any
		var raw map[string]RawMessage
		var typed struct {
			A RawMessage `json:"a"`
			B string     `json:"b"`
		}
		for _, target := range []any{&got, &raw, &typed} {
			if err := Unmarshal(doc, target); err != nil {
				t.Fatalf("Unmarshal(%q): %v", input, err)
			}
		}
		wantMap := want.(map[string]any)
		if !reflect.DeepEqual(got, want) || typed.B != wantMap["b"] {
			t.Fatalf("%q: got %v, want %v", input, got, want)
		}
		if !reflect.DeepEqual(raw, wantRaw) || !bytes.Equal(typed.A, wantRaw["a"]) {
			t.Fatalf("%q: raw %q and %q, want %q", input, raw, typed.A, wantRaw)
		}
		if string(doc) != input {
			t.Fatalf("Unmarshal changed its input %q", input)
		}
	}
}

// The library's own check decides which decoder path an input takes, so the
// corrected bytes must pass it, and match the standard library's reading.
func TestValidUTF8(t *testing.T) {
	check := func(in []byte) {
		out := ValidUTF8(in)
		if !utf8.Validate(out) || string(out) != string([]rune(string(in))) {
			t.Fatalf("ValidUTF8(%q) = %q", in, out)
		}
	}
	edge := []byte{'a', '"', '\\', 0x80, 0x9f, 0xa0, 0xbf, 0xc0, 0xc2, 0xe0, 0xed, 0xf0, 0xf4, 0xf5, 0xff}
	r := rand.New(rand.NewPCG(3, 4))
	for range 3000 {
		in := make([]byte, r.IntN(100))
		for i := range in {
			in[i] = edge[r.IntN(len(edge))]
		}
		check(in)
	}
	// More invalid bytes than the library records in one pass.
	check([]byte(strings.Repeat("\xffa", 20000)))
}

// TestUnmarshalWithOtherDecoder repeats the comparison with the decoder that
// arm64 uses, which the library can be told to use on amd64 as well. It reads
// the setting when the process starts, hence the second process.
func TestUnmarshalWithOtherDecoder(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("the other tests already run on this architecture's only decoder")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestUnmarshalMatchesStandardLibrary$", "-test.count=1")
	cmd.Env = append(os.Environ(), "SONIC_USE_OPTDEC=1", "SONIC_USE_FASTMAP=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %.2000s", err, out)
	}
}
