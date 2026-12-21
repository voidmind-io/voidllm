package spans

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func runeCost(w string) int { return utf8.RuneCountInString(w) }

func TestPlanKeepsEntityAtWindowBoundary(t *testing.T) {
	text := "あいうえおかき東京さしすせそたち"
	w := Plan(text, runeCost, 8, 2)
	idx := strings.Index(text, "東京")
	for _, x := range w {
		if x.Start <= idx && idx+len("東京") <= x.End {
			return
		}
	}
	t.Fatalf("no window holds the entity: %+v", w)
}

// TestPlanOverlapProperty checks, over random texts, budgets and overlaps with
// one token per rune, that every substring that starts and ends on a
// non-space character and is at most overlap runes long lies completely inside
// at least one window, and that every non-space character is covered.
func TestPlanOverlapProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	alphabet := []rune("abcdeäöü東京あい")
	for iter := range 400 {
		var b strings.Builder
		for n := 1 + rng.IntN(30); n > 0; n-- {
			for l := 1 + rng.IntN(14); l > 0; l-- {
				b.WriteRune(alphabet[rng.IntN(len(alphabet))])
			}
			if rng.IntN(5) > 0 {
				b.WriteString(strings.Repeat(" ", 1+rng.IntN(2)))
			}
		}
		text := b.String()
		maxTok := 3 + rng.IntN(30)
		overlap := rng.IntN(maxTok)
		wins := Plan(text, runeCost, maxTok, overlap)
		runes := []int{} // byte offsets of every rune start, plus the end
		for i := range text {
			runes = append(runes, i)
		}
		runes = append(runes, len(text))
		inWindow := func(s, e int) bool {
			for _, w := range wins {
				if w.Start <= s && e <= w.End {
					return true
				}
			}
			return false
		}
		for i := 0; i < len(runes)-1; i++ {
			r, _ := utf8.DecodeRuneInString(text[runes[i]:])
			if unicode.IsSpace(r) {
				continue
			}
			if !inWindow(runes[i], runes[i+1]) {
				t.Fatalf("iter %d: rune at %d uncovered (max %d overlap %d) %q %+v", iter, runes[i], maxTok, overlap, text, wins)
			}
			for j := i + 1; j < len(runes) && j-i <= overlap; j++ {
				last, _ := utf8.DecodeLastRuneInString(text[:runes[j]])
				if unicode.IsSpace(last) {
					continue
				}
				if !inWindow(runes[i], runes[j]) {
					t.Fatalf("iter %d: substring [%d,%d) %q lies in no window (max %d overlap %d) text %q windows %+v",
						iter, runes[i], runes[j], text[runes[i]:runes[j]], maxTok, overlap, text, wins)
				}
			}
		}
		for _, w := range wins {
			if cost := runeCost(strings.Join(strings.Fields(text[w.Start:w.End]), "")); cost > maxTok {
				t.Fatalf("iter %d: window over budget: %d > %d", iter, cost, maxTok)
			}
		}
	}
}
