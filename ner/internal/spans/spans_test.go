package spans

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSnapMovesInsideRuneToBoundaries(t *testing.T) {
	text := "東京都" // 3 runes, 9 bytes
	start, end := Snap(text, 1, 4)
	if start != 0 || end != 6 {
		t.Fatalf("Snap = %d,%d want 0,6", start, end)
	}
	start, end = Snap(text, 2, 100)
	if start != 0 || end != len(text) {
		t.Fatalf("Snap clamp = %d,%d want 0,%d", start, end, len(text))
	}
	if s, e := Snap("abc", 5, 2); s != 3 || e != 3 {
		t.Fatalf("Snap out of range = %d,%d want 3,3", s, e)
	}
}

func TestExpand(t *testing.T) {
	tests := []struct {
		name       string
		text       string
		start, end int
		want       string
	}{
		{"word piece grows to word", "Frau Schwarzkopf kam", 5, 11, "Schwarzkopf"},
		{"leading space of bpe token dropped", "Herr Müller", 4, 11, "Müller"},
		{"umlaut word", "Grüße von Jürgen", 12, 15, "Jürgen"},
		{"punctuation is not part of word", "Hallo Anna, wie", 6, 10, "Anna"},
		{"cjk is not expanded across the run", "山田太郎さんは東京に住んでいます", 0, 6, "山田"},
		{"cjk end inside rune is snapped", "山田太郎さん", 0, 4, "山田"},
		{"latin next to cjk", "名前はAliceです", 9, 12, "Alice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, e := Expand(tt.text, tt.start, tt.end)
			if got := tt.text[s:e]; got != tt.want {
				t.Fatalf("Expand = %q want %q", got, tt.want)
			}
			if err := Validate([]string{tt.text}, []Span{{Start: s, End: e, Score: 1}}); err != nil {
				t.Fatalf("result invalid: %v", err)
			}
		})
	}
	if s, e := Expand("a   b", 1, 4); s != e {
		t.Fatalf("whitespace-only span should be empty, got %d,%d", s, e)
	}
}

func TestMerge(t *testing.T) {
	in := []Span{
		{Index: 0, Start: 10, End: 20, Type: "PERSON", Score: 0.6},
		{Index: 0, Start: 15, End: 25, Type: "PERSON", Score: 0.9},
		{Index: 0, Start: 12, End: 14, Type: "ORG", Score: 0.7},
		{Index: 1, Start: 10, End: 20, Type: "PERSON", Score: 0.5},
		{Index: 0, Start: 30, End: 35, Type: "PERSON", Score: 0.5},
	}
	got := Merge(in)
	want := []Span{
		{Index: 0, Start: 10, End: 25, Type: "PERSON", Score: 0.9},
		{Index: 0, Start: 12, End: 14, Type: "ORG", Score: 0.7},
		{Index: 0, Start: 30, End: 35, Type: "PERSON", Score: 0.5},
		{Index: 1, Start: 10, End: 20, Type: "PERSON", Score: 0.5},
	}
	if len(got) != len(want) {
		t.Fatalf("Merge = %+v want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Merge[%d] = %+v want %+v", i, got[i], want[i])
		}
	}
}

func TestMergeKeepsTouchingSpansApart(t *testing.T) {
	got := Merge([]Span{
		{Index: 0, Start: 0, End: 6, Type: "LOCATION", Score: 0.9},
		{Index: 0, Start: 6, End: 12, Type: "LOCATION", Score: 0.8},
	})
	if len(got) != 2 {
		t.Fatalf("touching spans must stay separate: %+v", got)
	}
}

func TestRound3Clamps(t *testing.T) {
	if got := Round3(1.0005); got != 1 {
		t.Fatalf("Round3(1.0005) = %v", got)
	}
	if got := Round3(-0.2); got != 0 {
		t.Fatalf("Round3(-0.2) = %v", got)
	}
	if got := Round3(0.4996); got != 0.5 {
		t.Fatalf("Round3(0.4996) = %v", got)
	}
}

func TestValidate(t *testing.T) {
	texts := []string{"Grüße Anna", "x"}
	ok := Span{Index: 0, Start: 7, End: 10, Type: "PERSON", Score: 0.9}
	if err := Validate(texts, []Span{ok}); err != nil {
		t.Fatalf("valid span rejected: %v", err)
	}
	bad := []Span{
		{Index: 2, Start: 0, End: 1, Score: 1},
		{Index: -1, Start: 0, End: 1, Score: 1},
		{Index: 0, Start: 3, End: 3, Score: 1},
		{Index: 0, Start: 0, End: 13, Score: 1},
		{Index: 0, Start: 3, End: 5, Score: 1}, // start inside "ü"
		{Index: 0, Start: 0, End: 3, Score: 1}, // end inside "ü"
		{Index: 0, Start: 0, End: 2, Score: 1.5},
	}
	for i, sp := range bad {
		if err := Validate(texts, []Span{sp}); !errors.Is(err, ErrInvalidSpan) {
			t.Errorf("bad[%d] = %v want ErrInvalidSpan", i, err)
		}
	}
}

func TestGroup(t *testing.T) {
	window := "Anna Maria Müller lebt in Wien"
	toks := []Token{
		{Tag: "B-PER", Start: 0, End: 4, Score: 0.9},
		{Tag: "I-PER", Start: 5, End: 10, Score: 0.8},
		{Tag: "I-PER", Start: 11, End: 17, Score: 0.7},
		{Tag: "B-LOC", Start: 26, End: 30, Score: 0.99},
	}
	got := Group(window, toks, 100)
	if len(got) != 2 {
		t.Fatalf("Group = %+v", got)
	}
	if got[0].Start != 100 || got[0].End != 117 || got[0].Type != "PER" || got[0].Score != 0.8 {
		t.Fatalf("first span = %+v", got[0])
	}
	if got[1].Start != 126 || got[1].End != 130 || got[1].Type != "LOC" {
		t.Fatalf("second span = %+v", got[1])
	}
}

func TestGroupJoinsCJKTokensWithOffsetsInsideRunes(t *testing.T) {
	window := "山田太郎さんは東京に"
	toks := []Token{
		{Tag: "B-PER", Start: 0, End: 1, Score: 1},
		{Tag: "I-PER", Start: 3, End: 4, Score: 1},
		{Tag: "I-PER", Start: 6, End: 7, Score: 1},
		{Tag: "I-PER", Start: 9, End: 10, Score: 1},
		{Tag: "B-LOC", Start: 21, End: 22, Score: 1},
		{Tag: "I-LOC", Start: 24, End: 25, Score: 1},
	}
	got := Group(window, toks, 0)
	if len(got) != 2 || window[got[0].Start:got[0].End] != "山田太郎" || window[got[1].Start:got[1].End] != "東京" {
		t.Fatalf("Group = %+v", got)
	}
}

func TestGroupKeepsTheLargestEnd(t *testing.T) {
	window := "Müller kam"
	toks := []Token{
		{Tag: "B-PER", Start: 0, End: 7, Score: 1},
		{Tag: "I-PER", Start: 1, End: 2, Score: 1},
	}
	got := Group(window, toks, 0)
	if len(got) != 1 || got[0].End != 7 {
		t.Fatalf("an overlapping shorter token must not shrink the span: %+v", got)
	}
}

func TestGroupBoundaries(t *testing.T) {
	window := "Anna Berta"
	// Two B tags stay separate; invalid and overlapping tokens do not panic.
	toks := []Token{
		{Tag: "B-PER", Start: 0, End: 4, Score: 1},
		{Tag: "B-PER", Start: 5, End: 10, Score: 1},
		{Tag: "I-PER", Start: 3, End: 9, Score: 1},
		{Tag: "I-PER", Start: -1, End: 3, Score: 1},
		{Tag: "I-PER", Start: 5, End: 99, Score: 1},
	}
	got := Group(window, toks, 0)
	if len(got) != 2 {
		t.Fatalf("Group = %+v", got)
	}
}

func fixedCost(w string) int { return utf8.RuneCountInString(w)/2 + 1 }

func TestPlanShortTextIsOneWindow(t *testing.T) {
	text := "  Hallo Welt  "
	w := Plan(text, fixedCost, 100, 10)
	if len(w) != 1 || text[w[0].Start:w[0].End] != "Hallo Welt" {
		t.Fatalf("Plan = %+v", w)
	}
	if Plan(" \n\t ", fixedCost, 100, 10) != nil {
		t.Fatal("blank text must give no windows")
	}
}

func TestPlanLongTextOverlapsAndCovers(t *testing.T) {
	text := strings.Repeat("alpha beta gamma delta ", 200)
	w := Plan(text, func(string) int { return 1 }, 50, 10)
	if len(w) < 5 {
		t.Fatalf("expected several windows, got %d", len(w))
	}
	covered := 0
	for i, x := range w {
		words := len(strings.Fields(text[x.Start:x.End]))
		if words > 50 {
			t.Fatalf("window %d holds %d words", i, words)
		}
		if text[x.Start] == ' ' || text[x.End-1] == ' ' {
			t.Fatalf("window %d not trimmed to words", i)
		}
		if i > 0 {
			if x.Start >= w[i-1].End {
				t.Fatalf("window %d does not overlap the previous one", i)
			}
			if x.Start <= w[i-1].Start {
				t.Fatalf("window %d does not advance", i)
			}
		}
		covered = x.End
	}
	if w[0].Start != 0 || covered != len(strings.TrimRight(text, " ")) {
		t.Fatalf("windows do not cover the text: %+v", w[len(w)-1])
	}
}

func TestPlanSplitsOversizedUnspacedText(t *testing.T) {
	text := strings.Repeat("山田太郎は東京に住んでいます", 100) // one "word"
	cost := func(w string) int { return utf8.RuneCountInString(w) }
	w := Plan(text, cost, 40, 8)
	if len(w) < 10 {
		t.Fatalf("expected many windows, got %d", len(w))
	}
	for i, x := range w {
		if n := utf8.RuneCountInString(text[x.Start:x.End]); n > 40 {
			t.Fatalf("window %d has %d tokens", i, n)
		}
		if !utf8.RuneStart(text[x.Start]) || (x.End < len(text) && !utf8.RuneStart(text[x.End])) {
			t.Fatalf("window %d cuts a character", i)
		}
	}
	if w[len(w)-1].End != len(text) {
		t.Fatal("last window must reach the end")
	}
}
