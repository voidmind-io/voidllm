package pii

import (
	"strings"
)

// lexFlags describes what a lexicon entry is and how it may be used.
type lexFlags uint8

const (
	// lexFirst marks a known given name.
	lexFirst lexFlags = 1 << iota
	// lexSurname marks a known family name.
	lexSurname
	// lexPlace marks a known place name.
	lexPlace
	// lexFirstSolo marks a given name that may match on its own.
	lexFirstSolo
	// lexSurnameSolo marks a family name that may match on its own.
	lexSurnameSolo
	// lexPlaceSolo marks a place that may match on its own.
	lexPlaceSolo
	// lexFirstColl marks a given name that is also an ordinary word.
	lexFirstColl
	// lexSurnameColl marks a family name that is also an ordinary word.
	lexSurnameColl
)

// Lexicon is the token level word store behind the large gazetteer packs
// (given names, family names, places). Unlike the term automaton used for the
// small packs, it is a hash map, which keeps tens of thousands of entries
// cheap in memory and start-up time. Entries are matched per word, not per
// character, and place entries may span several words.
//
// A Lexicon is read-only after construction and safe for concurrent use.
type Lexicon struct {
	words map[string]lexFlags
	// placeStart maps the first word of every multi word place entry to the
	// largest number of words of an entry that starts with it.
	placeStart map[string]int
	// nameType and placeType are the PII types of the spans the lexicon
	// reports. They come from the "# type:" header of the last name or place
	// gazetteer added and default to NAME and CITY.
	nameType, placeType string
	// stop holds the lower case words of the NER stoplist: greeting and
	// interface words that never count as a name on their own. It is only set
	// by NewCommonWordLexicon.
	stop map[string]struct{}
}

// newLexicon returns an empty Lexicon.
func newLexicon() *Lexicon {
	return &Lexicon{
		words:      make(map[string]lexFlags),
		placeStart: make(map[string]int),
		nameType:   "NAME",
		placeType:  "CITY",
	}
}

// empty reports whether the lexicon holds no entries.
func (l *Lexicon) empty() bool {
	return l == nil || len(l.words) == 0
}

// add merges a role gazetteer into the lexicon. Plain terms may match on
// their own unless the gazetteer is rules-only. Terms prefixed with "~" in
// the source file collide with ordinary words and only serve as evidence.
func (l *Lexicon) add(g Gazetteer) {
	var first, solo, coll lexFlags
	switch g.Role {
	case RoleFirstName:
		first, solo, coll = lexFirst, lexFirstSolo, lexFirstColl
	case RoleSurname:
		first, solo, coll = lexSurname, lexSurnameSolo, lexSurnameColl
	case RolePlace:
		first, solo = lexPlace, lexPlaceSolo
	default:
		return
	}
	if g.Type != "" {
		if g.Role == RolePlace {
			l.placeType = g.Type
		} else {
			l.nameType = g.Type
		}
	}
	put := func(term string, collides bool) {
		key := foldRunes(strings.TrimSpace(term))
		if key == "" {
			return
		}
		flags := first
		if collides {
			flags |= coll
		} else if !g.RulesOnly {
			flags |= solo
		}
		l.words[key] |= flags
		if g.Role == RolePlace {
			if sp := strings.IndexByte(key, ' '); sp > 0 {
				if n := strings.Count(key, " ") + 1; n > l.placeStart[key[:sp]] {
					l.placeStart[key[:sp]] = n
				}
			}
		}
	}
	for _, t := range g.Terms {
		put(t, false)
	}
	for _, t := range g.CollidingTerms {
		put(t, true)
	}
}

// lookup returns the flags of the folded word.
func (l *Lexicon) lookup(folded string) lexFlags {
	if l == nil {
		return 0
	}
	return l.words[folded]
}

// standaloneSpans returns the spans of words and places that may be reported
// without any other evidence. A given or family name is reported when it is
// capitalized, not at the start of a sentence, and not marked as colliding
// with an ordinary word. Places are reported when capitalized, also at the
// start of a sentence, because colliding places were dropped at pack build
// time.
func (l *Lexicon) standaloneSpans(text string, toks []nameTok) []Span {
	if l.empty() {
		return nil
	}
	var spans []Span
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if !t.capital || t.allCaps || t.numeric {
			continue
		}
		key := lowerASCIIOrFold(text[t.start:t.end])
		if n, ok := l.matchPlace(text, toks, i, key); ok {
			spans = append(spans, Span{Start: t.start, End: toks[i+n-1].end, Type: l.placeType})
			i += n - 1
			continue
		}
		if t.sentStart {
			continue
		}
		flags := l.lookup(key)
		minRunes := 4
		// A collision mark from any pack vetoes a plain entry of another
		// pack: a word that is an ordinary word in one language is no
		// evidence on its own.
		switch {
		case flags&lexSurnameSolo != 0 && flags&lexSurnameColl == 0:
		case flags&lexFirstSolo != 0 && flags&lexFirstColl == 0:
			minRunes = 3
		case flags == 0:
			flags = l.compoundFirstName(text, t)
			if flags&lexFirstSolo == 0 {
				continue
			}
			minRunes = 3
		default:
			continue
		}
		if t.runes < minRunes {
			continue
		}
		spans = append(spans, Span{Start: t.start, End: t.end, Type: l.nameType})
	}
	return spans
}

// compoundFirstName reports the first name flags of a hyphenated token whose
// every part is a standalone given name (for example "Anna-Lena").
func (l *Lexicon) compoundFirstName(text string, t nameTok) lexFlags {
	word := text[t.start:t.end]
	if !strings.Contains(word, "-") {
		return 0
	}
	parts := strings.Split(word, "-")
	for _, p := range parts {
		if p == "" || l.lookup(lowerASCIIOrFold(p))&lexFirstSolo == 0 {
			return 0
		}
	}
	return lexFirst | lexFirstSolo
}

// matchPlace looks for a place entry that starts at token i and returns the
// number of tokens it covers. Longer entries win. Words of a multi word place
// must be separated by exactly one space. firstKey is the folded first token.
func (l *Lexicon) matchPlace(text string, toks []nameTok, i int, firstKey string) (int, bool) {
	maxN := l.placeStart[firstKey]
	if rest := len(toks) - i; rest < maxN {
		maxN = rest
	}
	for n := maxN; n >= 2; n-- {
		if !singleSpaced(text, toks, i, n) {
			continue
		}
		key := foldRunes(text[toks[i].start:toks[i+n-1].end])
		if l.words[key]&lexPlaceSolo != 0 {
			return n, true
		}
	}
	if l.words[firstKey]&lexPlaceSolo != 0 {
		return 1, true
	}
	return 0, false
}

// singleSpaced reports whether n tokens starting at i are separated by single
// spaces only.
func singleSpaced(text string, toks []nameTok, i, n int) bool {
	for k := i; k < i+n-1; k++ {
		if toks[k+1].start-toks[k].end != 1 || text[toks[k].end] != ' ' {
			return false
		}
	}
	return true
}
