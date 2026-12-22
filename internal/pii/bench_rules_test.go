package pii

import (
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// benchDense is an identifier rich paragraph: a digit every few words.
const benchDense = "Sehr geehrte Damen und Herren, wir moechten das Meeting am Dienstag um 14:30 Uhr verschieben. " +
	"Bitte senden Sie den Bericht an das Team und pruefen Sie die Version 2.4.1 vor dem Release am 12.03.2025. " +
	"The quarterly numbers show a growth of 12 percent compared to last year, while costs stayed flat. " +
	"Herr Schmidt aus Hamburg hat am Telefon 040 1234567 angerufen und nach der Rechnung 2024-0815 gefragt. " +
	"Please contact support@example.com for details. IBAN DE89370400440532013000, Kennzeichen HH AB 1234. "

// benchProse is ordinary prose with very few digits, closer to a typical chat
// prompt.
const benchProse = "Sehr geehrte Damen und Herren, wir moechten das Meeting am Dienstag verschieben und bitten " +
	"um Ihr Verstaendnis. Bitte senden Sie den Bericht an das Team und pruefen Sie die Unterlagen vor dem " +
	"naechsten Release. The quarterly numbers show a solid growth compared to last year, while costs stayed " +
	"flat and the team kept shipping features without major incidents. Herr Schmidt aus Hamburg hat am " +
	"Telefon angerufen und nach der Rechnung gefragt, die im Anhang der letzten Nachricht zu finden ist. " +
	"Please contact the support team for details about the new release and the schedule for next week. " +
	"Wir haben 3 Optionen geprueft und empfehlen die zweite. "

func benchText(para string, n int) string {
	var b strings.Builder
	for b.Len() < n {
		b.WriteString(para)
	}
	return b.String()[:n]
}

func benchDetector(b *testing.B, d Detector, text string) {
	b.Helper()
	b.SetBytes(int64(len(text)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := d.Find(text); err != nil {
			b.Fatal(err)
		}
	}
}

func legacyDetector(b *testing.B) Detector {
	b.Helper()
	d, err := NewRegexDetector(DefaultPatterns())
	if err != nil {
		b.Fatal(err)
	}
	return d
}

func rulesDetector(b *testing.B) Detector {
	b.Helper()
	d, err := NewRulesDetector(RulesOptions{Checksums: true, GermanIDs: true})
	if err != nil {
		b.Fatal(err)
	}
	return d
}

func BenchmarkLegacyDense2KB(b *testing.B) {
	benchDetector(b, legacyDetector(b), benchText(benchDense, 2048))
}
func BenchmarkLegacyDense20KB(b *testing.B) {
	benchDetector(b, legacyDetector(b), benchText(benchDense, 20480))
}
func BenchmarkLegacyProse2KB(b *testing.B) {
	benchDetector(b, legacyDetector(b), benchText(benchProse, 2048))
}
func BenchmarkLegacyProse20KB(b *testing.B) {
	benchDetector(b, legacyDetector(b), benchText(benchProse, 20480))
}
func BenchmarkRulesDense2KB(b *testing.B) {
	benchDetector(b, rulesDetector(b), benchText(benchDense, 2048))
}
func BenchmarkRulesDense20KB(b *testing.B) {
	benchDetector(b, rulesDetector(b), benchText(benchDense, 20480))
}
func BenchmarkRulesProse2KB(b *testing.B) {
	benchDetector(b, rulesDetector(b), benchText(benchProse, 2048))
}
func BenchmarkRulesProse20KB(b *testing.B) {
	benchDetector(b, rulesDetector(b), benchText(benchProse, 20480))
}

// pipelineDetector combines detectors the way the request walker does.
type pipelineDetector []Detector

func (p pipelineDetector) Find(text string) ([]Span, error) {
	var spans []Span
	for _, d := range p {
		found, err := d.Find(text)
		if err != nil {
			return nil, err
		}
		spans = append(spans, found...)
	}
	return spans, nil
}

func defaultsPipeline(b *testing.B, packs ...string) Detector {
	b.Helper()
	rules, err := NewRulesDetector(RulesOptions{Checksums: true, GermanIDs: true})
	if err != nil {
		b.Fatal(err)
	}
	out := pipelineDetector{rules}
	var lex *Lexicon
	if len(packs) > 0 {
		g, err := LoadGazetteerDetector(config.PIIGazetteerConfig{Packs: packs})
		if err != nil {
			b.Fatal(err)
		}
		out = append(out, g)
		lex = g.Lexicon()
	}
	names, err := NewNameDetector(lex)
	if err != nil {
		b.Fatal(err)
	}
	return append(out, names)
}

func BenchmarkDefaultsDense2KB(b *testing.B) {
	benchDetector(b, defaultsPipeline(b), benchText(benchDense, 2048))
}
func BenchmarkDefaultsDense20KB(b *testing.B) {
	benchDetector(b, defaultsPipeline(b), benchText(benchDense, 20480))
}
func BenchmarkDefaultsProse2KB(b *testing.B) {
	benchDetector(b, defaultsPipeline(b), benchText(benchProse, 2048))
}
func BenchmarkDefaultsProse20KB(b *testing.B) {
	benchDetector(b, defaultsPipeline(b), benchText(benchProse, 20480))
}
func BenchmarkAllPacksProse2KB(b *testing.B) {
	benchDetector(b, defaultsPipeline(b, largePacks...), benchText(benchProse, 2048))
}
func BenchmarkAllPacksProse20KB(b *testing.B) {
	benchDetector(b, defaultsPipeline(b, largePacks...), benchText(benchProse, 20480))
}
func BenchmarkAllPacksDense2KB(b *testing.B) {
	benchDetector(b, defaultsPipeline(b, largePacks...), benchText(benchDense, 2048))
}
func BenchmarkAllPacksDense20KB(b *testing.B) {
	benchDetector(b, defaultsPipeline(b, largePacks...), benchText(benchDense, 20480))
}

// BenchmarkFilterChat10KB anonymizes a chat completions body of about 10 KB
// with the default rule families.
func BenchmarkFilterChat10KB(b *testing.B) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"` + benchText(benchDense, 10240) + `"}]}`)
	engine := NewEngine([]byte("bench-secret-bench-secret-bench!"), []Detector{defaultsPipeline(b)})
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := engine.NewFilter("org").AnonymizeJSON(body); err != nil {
			b.Fatal(err)
		}
	}
}
