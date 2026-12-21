//go:build cgo && ORT

package integration

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

// corpusPath is the synthetic evaluation corpus of the main module.
const corpusPath = "../../internal/pii/testdata/eval/corpus.jsonl"

type goldSpan struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Type  string `json:"type"`
}

type sample struct {
	Text  string     `json:"text"`
	Spans []goldSpan `json:"spans"`
}

func loadCorpus(t *testing.T) []sample {
	t.Helper()
	f, err := os.Open(corpusPath)
	if err != nil {
		t.Fatalf("open corpus: %v", err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Logf("close corpus: %v", err)
		}
	}()
	var out []sample
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var s sample
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			t.Fatalf("parse corpus: %v", err)
		}
		out = append(out, s)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestQualityNameRecall measures the model-only NAME recall of DistilBERT on
// the TestEval corpus: a gold NAME span counts as found when any PERSON span
// overlaps it. The union with the tier-1 rules (about 0.91 in the
// measurement report) is not reproducible here, because the rules live in the
// main module; the model-only figure is about 0.87.
func TestQualityNameRecall(t *testing.T) {
	h := start(t, distil(t), nil)
	corpus := loadCorpus(t)
	gold, hit := 0, 0
	for b := 0; b < len(corpus); b += 8 {
		batch := corpus[b:min(b+8, len(corpus))]
		texts := make([]string, len(batch))
		for i, s := range batch {
			texts[i] = s.Text
		}
		found := h.detect(texts, []string{"PERSON", "ORG", "LOCATION"}, 0.5)
		for i, s := range batch {
			for _, g := range s.Spans {
				if g.Type != "NAME" {
					continue
				}
				gold++
				if overlaps(found, i, g) {
					hit++
				}
			}
		}
	}
	recall := float64(hit) / float64(gold)
	t.Logf("NAME recall (model only, overlap match, min_score 0.5): %.3f (%d of %d gold spans)", recall, hit, gold)
	if gold < 800 {
		t.Fatalf("corpus has only %d NAME spans", gold)
	}
	if recall < 0.85 {
		t.Fatalf("NAME recall %.3f below 0.85", recall)
	}
}

func overlaps(found []spans.Span, index int, g goldSpan) bool {
	for _, sp := range found {
		if sp.Index == index && sp.Type == "PERSON" && sp.Start < g.End && g.Start < sp.End {
			return true
		}
	}
	return false
}

// TestLatency1KB checks that a 1 KB text is answered with p50 < 50 ms.
func TestLatency1KB(t *testing.T) {
	h := start(t, distil(t), nil)
	para := "Sehr geehrte Frau Schwarzkopf, vielen Dank für Ihre Nachricht aus München. Herr Müller wird sich morgen bei Ihnen melden, damit wir den Termin im Büro in Hamburg bestätigen können. "
	text := strings.Repeat(para, 1024/len(para)+1)[:1024]
	text = text[:strings.LastIndexByte(text, ' ')]
	for range 3 {
		h.detect([]string{text}, nil, 0.5)
	}
	var d []time.Duration
	for range 30 {
		start := time.Now()
		h.detect([]string{text}, nil, 0.5)
		d = append(d, time.Since(start))
	}
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	p50, p95 := d[len(d)/2], d[len(d)*95/100]
	t.Logf("1 KB latency over unix socket: p50 %v, p95 %v, max %v", p50, p95, slices.Max(d))
	limit := 50 * time.Millisecond
	if os.Getenv("NER_LATENCY_LIMIT_MS") != "" {
		v, err := time.ParseDuration(os.Getenv("NER_LATENCY_LIMIT_MS") + "ms")
		if err != nil {
			t.Fatal(err)
		}
		limit = v
	}
	if p50 >= limit {
		t.Fatalf("p50 %v is not below %v", p50, limit)
	}
}
