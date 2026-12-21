package model

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

// fakeTok tags every word listed in names as a B-PER token (or B-LOC for
// words listed in places) with score 0.9.
type fakeTok struct {
	names, places map[string]bool
	calls         atomic.Int32
	maxWindow     atomic.Int32
	fail          error
}

func (f *fakeTok) Cost(string) int { return 1 }

func (f *fakeTok) Classify(_ context.Context, windows []string) ([][]spans.Token, error) {
	f.calls.Add(1)
	if f.fail != nil {
		return nil, f.fail
	}
	out := make([][]spans.Token, len(windows))
	for i, w := range windows {
		if n := int32(len(strings.Fields(w))); n > f.maxWindow.Load() {
			f.maxWindow.Store(n)
		}
		pos := 0
		for _, word := range strings.Fields(w) {
			at := strings.Index(w[pos:], word) + pos
			pos = at + len(word)
			switch {
			case f.names[word]:
				out[i] = append(out[i], spans.Token{Tag: "B-PER", Start: at, End: at + len(word), Score: 0.9})
			case f.places[word]:
				out[i] = append(out[i], spans.Token{Tag: "B-LOC", Start: at, End: at + len(word), Score: 0.4})
			}
		}
	}
	return out, nil
}

func newFake() *fakeTok {
	return &fakeTok{names: map[string]bool{"Schwarzkopf": true, "Müller": true}, places: map[string]bool{"Wien": true}}
}

func TestTokClsDetect(t *testing.T) {
	f := newFake()
	d := newTokCls([]tokRunner{f}, 400, 64, func() error { return nil })
	texts := []string{"Frau Schwarzkopf aus Wien", "", "nichts hier", "Herr Müller"}
	got, err := d.Detect(context.Background(), texts, []string{"PERSON", "LOCATION"}, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("spans = %+v", got)
	}
	if got[0].Index != 0 || texts[0][got[0].Start:got[0].End] != "Schwarzkopf" || got[0].Type != "PERSON" {
		t.Fatalf("first = %+v", got[0])
	}
	if got[1].Index != 3 || texts[3][got[1].Start:got[1].End] != "Müller" {
		t.Fatalf("second = %+v", got[1])
	}
	low, err := d.Detect(context.Background(), texts[:1], []string{"PERSON", "LOCATION"}, 0.3)
	if err != nil || len(low) != 2 {
		t.Fatalf("min_score 0.3 = %+v, %v", low, err)
	}
	only, err := d.Detect(context.Background(), texts[:1], []string{"LOCATION"}, 0.3)
	if err != nil || len(only) != 1 || only[0].Type != "LOCATION" {
		t.Fatalf("label filter = %+v, %v", only, err)
	}
}

func TestTokClsLongTextChunksAndMerges(t *testing.T) {
	f := newFake()
	d := newTokCls([]tokRunner{f}, 20, 5, func() error { return nil })
	words := make([]string, 0, 300)
	for i := range 300 {
		if i%50 == 25 {
			words = append(words, "Müller")
		} else {
			words = append(words, "wort")
		}
	}
	text := strings.Join(words, " ")
	got, err := d.Detect(context.Background(), []string{text}, []string{"PERSON"}, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	if f.maxWindow.Load() > 20 {
		t.Fatalf("window of %d words exceeds the budget", f.maxWindow.Load())
	}
	if f.calls.Load() < 2 {
		t.Fatalf("expected several inference calls, got %d", f.calls.Load())
	}
	if len(got) != 6 {
		t.Fatalf("got %d spans, want 6 (overlap duplicates must merge): %+v", len(got), got)
	}
	if err := spans.Validate([]string{text}, got); err != nil {
		t.Fatal(err)
	}
	for _, sp := range got {
		if text[sp.Start:sp.End] != "Müller" {
			t.Fatalf("span covers %q", text[sp.Start:sp.End])
		}
	}
}

func TestTokClsErrors(t *testing.T) {
	f := newFake()
	f.fail = errors.New("boom")
	d := newTokCls([]tokRunner{f}, 400, 64, func() error { return nil })
	if _, err := d.Detect(context.Background(), []string{"Müller"}, []string{"PERSON"}, 0.5); err == nil {
		t.Fatal("runner error must surface")
	}
}

func TestTokClsWaitsForWorkerAndHonoursContext(t *testing.T) {
	d := newTokCls([]tokRunner{newFake()}, 400, 64, func() error { return nil })
	held, err := d.workers.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err = d.Detect(ctx, []string{"Müller"}, []string{"PERSON"}, 0.5)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v want deadline exceeded", err)
	}
	d.workers.release(held)
	if _, err := d.Detect(context.Background(), []string{"Müller"}, []string{"PERSON"}, 0.5); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

type fakeGLiNER struct {
	sawTexts int
	ents     []glinerEntity
}

func (f *fakeGLiNER) Extract(_ context.Context, texts, prompts []string) ([][]glinerEntity, error) {
	f.sawTexts = len(texts)
	if f.ents != nil {
		return [][]glinerEntity{f.ents}, nil
	}
	out := make([][]glinerEntity, len(texts))
	for i, t := range texts {
		if at := strings.Index(t, "山田"); at >= 0 {
			// end offset inside a rune, as seen with CJK tokenizers
			out[i] = append(out[i], glinerEntity{Prompt: "person", Start: at, End: at + 4, Score: 0.8})
		}
		if at := strings.Index(t, "Wien"); at >= 0 {
			out[i] = append(out[i], glinerEntity{Prompt: "location", Start: at, End: at + 4, Score: 0.3})
		}
	}
	return out, nil
}

func TestGLiNERDetect(t *testing.T) {
	f := &fakeGLiNER{}
	d := newGLiNER([]glinerRunner{f}, func() error { return nil })
	texts := []string{"  ", "山田太郎は Wien", "Wien"}
	got, err := d.Detect(context.Background(), texts, []string{"PERSON", "LOCATION"}, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	if f.sawTexts != 2 {
		t.Fatalf("blank texts must be skipped, runner saw %d", f.sawTexts)
	}
	if len(got) != 1 || got[0].Index != 1 || got[0].Type != "PERSON" {
		t.Fatalf("spans = %+v", got)
	}
	if err := spans.Validate(texts, got); err != nil {
		t.Fatal(err)
	}
	if texts[1][got[0].Start:got[0].End] != "山田" {
		t.Fatalf("span = %q", texts[1][got[0].Start:got[0].End])
	}
	all, err := d.Detect(context.Background(), texts, []string{"LOCATION"}, 0.2)
	if err != nil || len(all) != 2 {
		t.Fatalf("location spans = %+v, %v", all, err)
	}
}

func TestGLiNERExpandsToWholeWordsAndRoundsBeforeFiltering(t *testing.T) {
	f := &fakeGLiNER{ents: []glinerEntity{
		{Prompt: "person", Start: 5, End: 12, Score: 0.4996}, // "Schwarz" of "Schwarzkopf"
		{Prompt: "location", Start: 20, End: 26, Score: 1.0004},
	}}
	d := newGLiNER([]glinerRunner{f}, func() error { return nil })
	text := "Frau Schwarzkopf aus München"
	got, err := d.Detect(context.Background(), []string{text}, []string{"PERSON", "LOCATION"}, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("0.4996 rounds to 0.5 and must pass min_score 0.5: %+v", got)
	}
	if text[got[0].Start:got[0].End] != "Schwarzkopf" {
		t.Fatalf("span not expanded to the word: %q", text[got[0].Start:got[0].End])
	}
	if got[1].Score != 1 {
		t.Fatalf("score = %v, want clamped 1", got[1].Score)
	}
}

func TestDistinctRejectsSharedSessions(t *testing.T) {
	a, b := new(int), new(int)
	if err := distinct([]*int{a, b}); err != nil {
		t.Fatal(err)
	}
	if err := distinct([]*int{a, b, a}); err == nil {
		t.Fatal("shared session must be rejected")
	}
}

func TestDefaultParallelism(t *testing.T) {
	for cpus, want := range map[int][2]int{1: {1, 1}, 2: {1, 2}, 4: {1, 4}, 6: {2, 3}, 12: {4, 3}, 64: {4, 16}} {
		w, th := DefaultParallelism(cpus)
		if w != want[0] || th != want[1] {
			t.Errorf("DefaultParallelism(%d) = %d,%d want %v", cpus, w, th, want)
		}
	}
}
