package pii

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestAnonymize_NamesAcrossViews introduces a name in one place of a long text
// and repeats it where only another reading of the text finds it, and the other
// way round.
func TestAnonymize_NamesAcrossViews(t *testing.T) {
	t.Parallel()
	gap := strings.Repeat("Das ist ein Satz ohne Belang. ", 95)
	for name, text := range map[string]string{
		"title, then behind an escape":   "Herr Kowalzik kommt. " + gap + `\nKowalzik`,
		"title, then spelled as escape":  "Herr Kowalzik kommt. " + gap + `Danach ging K\u006fwalzik heim.`,
		"behind an escape, then title":   `Danach ging\nKowalzik heim. ` + gap + "Herr Kowalzik kommt.",
		"mail, then escaped name":        "Mail jens.kowalzik@rpsf.de. " + gap + `\tKowalzik`,
		"escaped mail, then plain name":  `Mail\njens.kowalzik@rpsf.de. ` + gap + "Kowalzik",
		"title behind escape, then name": `x\nHerr Kowalzik kommt. ` + gap + "Danach ging Kowalzik heim.",
		"twice serialized":               "Herr Kowalzik kommt. " + gap + `\\\\nKowalzik`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := serializedTextFilter(t)
			body := serialized(t, map[string]any{"model": "m", "messages": []any{map[string]any{"role": "user", "content": text}}})
			out, err := f.AnonymizeJSON([]byte(body))
			if err != nil {
				t.Fatal(err)
			}
			if s := string(out); strings.Contains(s, "owalzik") {
				t.Errorf("name left in %s", s)
			}
			var names []string
			restored := string(out)
			for _, r := range f.Replacements() {
				if r.Type == "NAME" {
					names = append(names, r.Original)
				}
				restored = strings.ReplaceAll(restored, r.Pseudonym, r.Original)
			}
			if len(names) != 1 || names[0] != "Kowalzik" {
				t.Errorf("names = %q, want one pseudonym for Kowalzik", names)
			}
			if !json.Valid([]byte(restored)) {
				t.Errorf("not JSON: %s", restored)
			}
		})
	}
}

// TestAnonymize_ShortCueNextToPunctuation finds values behind a short cue word
// that punctuation of serialized text is glued to, and nothing more in prose.
func TestAnonymize_ShortCueNextToPunctuation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, text, secret string
	}{
		{"object", `{"note":"PLZ 14288"}`, "14288"},
		{"array", `["row","SVNR 3152260550"]`, "3152260550"},
		{"assignment", `payload="LANR 352404375"`, "352404375"},
		{"emoji before the cue", `{"note":"😀PLZ: 14288"}`, "14288"},
		{"serialized", `{\"note\":\"PLZ 14288\"}`, "14288"},
		{"cue inside a longer word", "Die XPLZ 14288 ist ein Teil.", ""},
		{"cue joined by a hyphen", "Der PLZ-lose 14288 Artikel.", ""},
		{"cue joined by a slash", "Ref a/plzb 14288.", ""},
		{"no cue", `{"note":"Menge 14288"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := serializedTextFilter(t)
			out, _, err := newDetectFunc(f.detectors, f.pseudonymFor)(tt.text)
			if err != nil {
				t.Fatal(err)
			}
			if tt.secret == "" && out != tt.text {
				t.Errorf("replaced in %s", out)
			}
			if tt.secret != "" && strings.Contains(out, tt.secret) {
				t.Errorf("value left in %s", out)
			}
		})
	}
}

// TestRestore_ArrayDocuments restores originals that need escaping into a
// complete array document in a text field.
func TestRestore_ArrayDocuments(t *testing.T) {
	t.Parallel()
	const original = `Max "M" Muster`
	f := newTestFilter(t)
	p, err := f.pseudonymFor("NAME", original)
	if err != nil {
		t.Fatal(err)
	}
	body := serialized(t, map[string]any{"content": []any{map[string]any{"type": "text", "text": `[{"who":"` + p + `"}]`}}})
	native, err := f.RestoreNative([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string][]byte{"native": native, "chat": f.RestoreChat([]byte(body))} {
		var got struct{ Content []struct{ Text string } }
		var doc []struct{ Who string }
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := json.Unmarshal([]byte(got.Content[0].Text), &doc); err != nil || doc[0].Who != original {
			t.Errorf("%s: text = %q (%v)", name, got.Content[0].Text, err)
		}
	}
}

// TestAnonymizeNative_QuotedText scans quoted text with a raw line break as the
// text it is.
func TestAnonymizeNative_QuotedText(t *testing.T) {
	t.Parallel()
	const quoted = "\"Zeile eins\nMail jens@rpsf.de\""
	for format, body := range map[NativeFormat]map[string]any{
		NativeMessages: {"model": "m", "messages": []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t", "content": quoted}}}}},
		NativeResponses: {"model": "m", "input": []any{map[string]any{"type": "function_call_output", "call_id": "c", "output": quoted}}},
	} {
		f := serializedTextFilter(t)
		out, err := f.AnonymizeNative(format, []byte(serialized(t, body)))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), "jens@") || !strings.Contains(string(out), `\"Zeile eins\nMail PII_EM_`) {
			t.Errorf("out = %s", out)
		}
	}
}
