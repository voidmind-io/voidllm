package pii

import (
	"regexp"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// builtinCodes lists every fixed code of typeAbbrev with its type. The hint
// table must cover exactly these.
var builtinCodes = map[string]string{
	"NM": "NAME", "PN": "PERSON", "EM": "EMAIL", "PH": "PHONE", "IB": "IBAN",
	"CC": "CREDIT_CARD", "TX": "TAX_ID", "CT": "CITY", "LO": "LOCATION",
	"OR": "ORG", "CO": "COMPANY", "IP": "IP_ADDRESS", "TN": "DE_TAX_NUMBER",
	"SS": "DE_SOCIAL_SECURITY", "KZ": "DE_KFZ", "ID": "DE_ID_CARD",
	"PP": "DE_PASSPORT", "PZ": "DE_PLZ", "HR": "DE_HANDELSREGISTER",
	"VA": "DE_VAT_ID", "LN": "DE_LANR", "BN": "DE_BSNR",
	"HI": "DE_HEALTH_INSURANCE", "FS": "DE_FUEHRERSCHEIN",
}

func TestSystemHint_TableMatchesTypeAbbrev(t *testing.T) {
	t.Parallel()
	if len(hintCodes) != len(builtinCodes) {
		t.Fatalf("hintCodes has %d rows, want %d", len(hintCodes), len(builtinCodes))
	}
	seen := map[string]bool{}
	for _, c := range hintCodes {
		code := typeAbbrev(c.typ)
		if builtinCodes[code] != c.typ {
			t.Errorf("hint row %q has code %q, expected type %q for that code", c.typ, code, builtinCodes[code])
		}
		if seen[code] {
			t.Errorf("code %q listed twice", code)
		}
		seen[code] = true
		if !strings.Contains(SystemHint, " "+code+" "+c.meaning) {
			t.Errorf("hint lacks %q", code+" "+c.meaning)
		}
	}
}

func TestSystemHint_ShapeAndText(t *testing.T) {
	t.Parallel()
	if nativeCanonicalRe.MatchString(SystemHint) || regexp.MustCompile(`PII_[A-Za-z0-9]{2}_`).MatchString(SystemHint) {
		t.Errorf("hint contains the pseudonym shape")
	}
	if strings.ContainsAny(SystemHint, "–—") {
		t.Errorf("hint contains a dash character other than the hyphen")
	}
	if buildSystemHint() != SystemHint {
		t.Errorf("hint is not deterministic")
	}
}

func hintOf(t *testing.T, format HintFormat, body string) map[string]jsonx.RawMessage {
	t.Helper()
	out, err := AddSystemHint(format, []byte(body))
	if err != nil {
		t.Fatalf("AddSystemHint: %v", err)
	}
	var doc map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(out, &doc); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	return doc
}

func TestAddSystemHint_Chat(t *testing.T) {
	t.Parallel()
	type msg struct {
		Role    string           `json:"role"`
		Content jsonx.RawMessage `json:"content"`
	}
	get := func(body string) []msg {
		var msgs []msg
		if err := jsonx.Unmarshal(hintOf(t, HintChat, body)["messages"], &msgs); err != nil {
			t.Fatal(err)
		}
		return msgs
	}
	str := func(raw jsonx.RawMessage) string {
		var s string
		if err := jsonx.Unmarshal(raw, &s); err != nil {
			t.Fatalf("not a string: %s", raw)
		}
		return s
	}

	m := get(`{"model":"x","messages":[{"role":"user","content":"hi"}]}`)
	if len(m) != 2 || m[0].Role != "system" || str(m[0].Content) != SystemHint || m[1].Role != "user" {
		t.Errorf("no system: %+v", m)
	}

	m = get(`{"messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"hi"}]}`)
	if len(m) != 2 || str(m[0].Content) != "Be brief.\n\n"+SystemHint {
		t.Errorf("string system: %+v", m)
	}

	m = get(`{"messages":[{"role":"system","content":[{"type":"text","text":"Be brief.","cache_control":{"type":"ephemeral"}}]},{"role":"user","content":"hi"}]}`)
	var parts []map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(m[0].Content, &parts); err != nil || len(parts) != 2 {
		t.Fatalf("array system: %s", m[0].Content)
	}
	if _, ok := parts[0]["cache_control"]; !ok {
		t.Errorf("user cache_control lost")
	}
	if _, ok := parts[1]["cache_control"]; ok || str(parts[1]["text"]) != SystemHint {
		t.Errorf("hint part wrong: %v", parts[1])
	}

	m = get(`{"messages":[{"role":"developer","content":"Dev."},{"role":"user","content":"hi"}]}`)
	if len(m) != 3 || m[0].Role != "system" || str(m[0].Content) != SystemHint || m[1].Role != "developer" {
		t.Errorf("developer first: %+v", m)
	}

	m = get(`{"messages":[]}`)
	if len(m) != 1 || m[0].Role != "system" {
		t.Errorf("empty messages: %+v", m)
	}
}

func TestAddSystemHint_Messages(t *testing.T) {
	t.Parallel()
	var s string
	doc := hintOf(t, HintMessages, `{"system":"Be brief.","messages":[]}`)
	if err := jsonx.Unmarshal(doc["system"], &s); err != nil || s != "Be brief.\n\n"+SystemHint {
		t.Errorf("string system: %s", doc["system"])
	}
	doc = hintOf(t, HintMessages, `{"messages":[]}`)
	if err := jsonx.Unmarshal(doc["system"], &s); err != nil || s != SystemHint {
		t.Errorf("absent system: %s", doc["system"])
	}
	doc = hintOf(t, HintMessages, `{"system":null,"messages":[]}`)
	if err := jsonx.Unmarshal(doc["system"], &s); err != nil || s != SystemHint {
		t.Errorf("null system: %s", doc["system"])
	}
	doc = hintOf(t, HintMessages, `{"system":[{"type":"text","text":"A","cache_control":{"type":"ephemeral"}}],"messages":[]}`)
	var blocks []map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(doc["system"], &blocks); err != nil || len(blocks) != 2 {
		t.Fatalf("array system: %s", doc["system"])
	}
	if _, ok := blocks[0]["cache_control"]; !ok {
		t.Errorf("user cache_control lost")
	}
	if _, ok := blocks[1]["cache_control"]; ok {
		t.Errorf("hint block carries cache_control")
	}
	if err := jsonx.Unmarshal(blocks[1]["text"], &s); err != nil || s != SystemHint {
		t.Errorf("hint block text: %s", blocks[1]["text"])
	}
}

func TestAddSystemHint_Responses(t *testing.T) {
	t.Parallel()
	var s string
	doc := hintOf(t, HintResponses, `{"instructions":"Be brief.","input":"x"}`)
	if err := jsonx.Unmarshal(doc["instructions"], &s); err != nil || s != "Be brief.\n\n"+SystemHint {
		t.Errorf("instructions: %s", doc["instructions"])
	}
	doc = hintOf(t, HintResponses, `{"input":"x"}`)
	if err := jsonx.Unmarshal(doc["instructions"], &s); err != nil || s != SystemHint {
		t.Errorf("absent instructions: %s", doc["instructions"])
	}
}

func TestAddSystemHint_UnexpectedShapes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		format HintFormat
		body   string
	}{
		{"not json", HintChat, `nope`},
		{"null body", HintMessages, `null`},
		{"array body", HintChat, `[]`},
		{"chat without messages", HintChat, `{"prompt":"x"}`},
		{"chat messages not array", HintChat, `{"messages":"x"}`},
		{"chat system content null", HintChat, `{"messages":[{"role":"system","content":null}]}`},
		{"chat system content number", HintChat, `{"messages":[{"role":"system","content":5}]}`},
		{"messages system object", HintMessages, `{"system":{"a":1}}`},
		{"responses instructions array", HintResponses, `{"instructions":[1]}`},
		{"unknown format", HintFormat(99), `{}`},
	}
	for _, tc := range cases {
		if _, err := AddSystemHint(tc.format, []byte(tc.body)); err != ErrHintShape {
			t.Errorf("%s: err = %v, want ErrHintShape", tc.name, err)
		}
	}
}

func TestAddSystemHint_DoesNotModifyInput(t *testing.T) {
	t.Parallel()
	in := []byte(`{"system":"A","messages":[]}`)
	orig := string(in)
	if _, err := AddSystemHint(HintMessages, in); err != nil {
		t.Fatal(err)
	}
	if string(in) != orig {
		t.Errorf("input modified")
	}
}
