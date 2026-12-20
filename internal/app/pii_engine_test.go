package app

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func boolPtr(b bool) *bool { return &b }

// TestBuildPIIEngine_DefaultRules verifies that the engine built from a
// minimal enabled config applies the validated IBAN, German identifier and
// name rules, and that restoring the response gives the original text back.
func TestBuildPIIEngine_DefaultRules(t *testing.T) {
	t.Parallel()

	cfg := config.PIIConfig{Enabled: boolPtr(true), Action: "pseudonymize"}
	engine, err := buildPIIEngine(bytes.Repeat([]byte{7}, 32), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("buildPIIEngine: %v", err)
	}
	defer engine.Close()

	body := `{"model":"m","messages":[{"role":"user","content":"Sehr geehrter Herr Okonkwo, IBAN GB29 NWBK 6016 1331 9268 19, Kennzeichen M XY 999, PLZ 10115."}]}`
	f := engine.NewFilter("org-1")
	out, err := f.AnonymizeJSON([]byte(body))
	if err != nil {
		t.Fatalf("AnonymizeJSON: %v", err)
	}
	for _, secret := range []string{"Okonkwo", "NWBK", "M XY 999", "10115"} {
		if strings.Contains(string(out), secret) {
			t.Errorf("%q was not replaced in %s", secret, out)
		}
	}
	if !f.Touched() {
		t.Fatal("filter reports nothing replaced")
	}
	var got, want struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(f.Restore(out), &got); err != nil {
		t.Fatalf("decode restored body: %v", err)
	}
	if err := json.Unmarshal([]byte(body), &want); err != nil {
		t.Fatalf("decode original body: %v", err)
	}
	if got.Messages[0].Content != want.Messages[0].Content {
		t.Errorf("restore mismatch:\n got %s\nwant %s", got.Messages[0].Content, want.Messages[0].Content)
	}
}

// TestBuildPIIEngine_RulesOff verifies that switching the rule families off
// restores the format-only built-ins.
func TestBuildPIIEngine_RulesOff(t *testing.T) {
	t.Parallel()

	cfg := config.PIIConfig{
		Enabled: boolPtr(true),
		Action:  "pseudonymize",
		Rules: config.PIIRulesConfig{
			Checksums: boolPtr(false), GermanIDs: boolPtr(false), Names: boolPtr(false),
		},
	}
	engine, err := buildPIIEngine(bytes.Repeat([]byte{7}, 32), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("buildPIIEngine: %v", err)
	}
	defer engine.Close()

	body := `{"model":"m","messages":[{"role":"user","content":"Herr Okonkwo, IBAN GB29 NWBK 6016 1331 9268 19, Karte 4111111111111112."}]}`
	f := engine.NewFilter("org-1")
	out, err := f.AnonymizeJSON([]byte(body))
	if err != nil {
		t.Fatalf("AnonymizeJSON: %v", err)
	}
	if !strings.Contains(string(out), "Okonkwo") || !strings.Contains(string(out), "NWBK") {
		t.Errorf("name and foreign IBAN must stay with the rules off: %s", out)
	}
	if strings.Contains(string(out), "4111111111111112") {
		t.Errorf("legacy card pattern must still replace a 16 digit number: %s", out)
	}
}

// TestBuildPIIEngine_Packs verifies that selected Wikidata packs feed the
// gazetteer and the name rules.
func TestBuildPIIEngine_Packs(t *testing.T) {
	t.Parallel()

	cfg := config.PIIConfig{
		Enabled: boolPtr(true),
		Action:  "pseudonymize",
		Gazetteer: config.PIIGazetteerConfig{
			Enabled: boolPtr(true),
			Packs:   []string{"de-surnames", "de-firstnames-large", "de-places"},
		},
	}
	engine, err := buildPIIEngine(bytes.Repeat([]byte{7}, 32), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("buildPIIEngine: %v", err)
	}
	defer engine.Close()

	body := `{"model":"m","messages":[{"role":"user","content":"Das Protokoll schrieb Kowalski in Hamburg, Rückfragen an Manfred Kowalski."}]}`
	f := engine.NewFilter("org-1")
	out, err := f.AnonymizeJSON([]byte(body))
	if err != nil {
		t.Fatalf("AnonymizeJSON: %v", err)
	}
	for _, secret := range []string{"Kowalski", "Hamburg", "Manfred"} {
		if strings.Contains(string(out), secret) {
			t.Errorf("%q was not replaced in %s", secret, out)
		}
	}
}
