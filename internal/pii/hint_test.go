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
	"HI": "DE_HEALTH_INSURANCE", "FS": "DE_FUEHRERSCHEIN", "AH": "CH_AHV", "UI": "CH_UID", "AS": "AT_SVNR", "AD": "ADDRESS",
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
	isHint := func(m msg, role string) bool {
		var s string
		return m.Role == role && jsonx.Unmarshal(m.Content, &s) == nil && s == SystemHint
	}

	m := get(`{"model":"x","messages":[{"role":"user","content":"hi"}]}`)
	if len(m) != 2 || !isHint(m[0], "system") || m[1].Role != "user" {
		t.Errorf("no system: %+v", m)
	}

	m = get(`{"messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"hi"}]}`)
	if len(m) != 3 || string(m[0].Content) != `"Be brief."` || !isHint(m[1], "system") || m[2].Role != "user" {
		t.Errorf("string system: %+v", m)
	}

	m = get(`{"messages":[{"role":"developer","content":"Dev."},{"role":"user","content":"hi"}]}`)
	if len(m) != 3 || m[0].Role != "developer" || !isHint(m[1], "developer") || m[2].Role != "user" {
		t.Errorf("developer first: %+v", m)
	}

	m = get(`{"messages":[{"role":"system","content":"S"},{"role":"developer","content":[{"type":"text","text":"D","cache_control":{"type":"ephemeral"}}]},{"role":"user","content":"hi"}]}`)
	if len(m) != 4 || !isHint(m[2], "developer") || m[3].Role != "user" || !strings.Contains(string(m[1].Content), "cache_control") {
		t.Errorf("system then developer: %+v", m)
	}

	m = get(`{"messages":[{"role":"developer","content":"D"},{"role":"system","content":"S"},{"role":"user","content":"hi"}]}`)
	if len(m) != 4 || !isHint(m[2], "system") {
		t.Errorf("developer then system: %+v", m)
	}

	m = get(`{"messages":[{"role":"user","content":"hi"},{"role":"system","content":"late"}]}`)
	if len(m) != 3 || !isHint(m[0], "system") {
		t.Errorf("late system must not count as leading: %+v", m)
	}

	m = get(`{"messages":[]}`)
	if len(m) != 1 || !isHint(m[0], "system") {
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
