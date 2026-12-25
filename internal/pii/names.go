package pii

import (
	"fmt"
	"maps"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxNameTokens is the largest number of tokens a single name span covers,
// including particles such as "von der".
const maxNameTokens = 4

// maxTitleChain is the longest run of titles and salutations one name may
// carry ("Frau Prof. Dr. Dr. h. c."). The cap also keeps a long run of titles
// from being scanned again from every one of its words.
const maxTitleChain = 6

// titleKind classifies a word that introduces or extends a name.
type titleKind uint8

const (
	titleNone titleKind = iota
	// titleHonorific is a salutation such as "Herr" or "Mrs".
	titleHonorific
	// titleAcademic is an academic or professional title part such as "Dr"
	// or "Prof", including the pieces of "Dipl.-Ing." and "Dr. rer. nat.".
	titleAcademic
	// titleRole is a job title that may sit between a salutation and a name,
	// such as "Doktor" or "Direktor".
	titleRole
)

// titleWords maps lower case title words to their kind.
var titleWords = map[string]titleKind{
	"herr": titleHonorific, "herrn": titleHonorific, "frau": titleHonorific, "hr": titleHonorific,
	"fr": titleHonorific, "familie": titleHonorific, "fam": titleHonorific, "mr": titleHonorific,
	"mrs": titleHonorific, "ms": titleHonorific, "mx": titleHonorific, "miss": titleHonorific,
	"mister": titleHonorific, "sir": titleHonorific, "dame": titleHonorific,
	"dr": titleAcademic, "prof": titleAcademic, "dipl": titleAcademic, "ing": titleAcademic,
	"med": titleAcademic, "rer": titleAcademic, "nat": titleAcademic, "jur": titleAcademic,
	"phil": titleAcademic, "habil": titleAcademic, "mag": titleAcademic, "kfm": titleAcademic,
	"inf": titleAcademic, "dent": titleAcademic, "vet": titleAcademic, "priv": titleAcademic,
	"doz": titleAcademic, "univ": titleAcademic, "pol": titleAcademic, "oec": titleAcademic,
	"h": titleAcademic, "c": titleAcademic,
	"doktor": titleRole, "professor": titleRole, "direktor": titleRole, "direktorin": titleRole,
	"kollege": titleRole, "kollegin": titleRole, "präsident": titleRole, "präsidentin": titleRole,
	"kommissar": titleRole, "kommissarin": titleRole, "minister": titleRole, "ministerin": titleRole,
	"bürgermeister": titleRole, "bürgermeisterin": titleRole, "pfarrer": titleRole, "pastor": titleRole,
	"doctor": titleRole, "director": titleRole, "president": titleRole, "judge": titleRole,
}

// notNames are capitalized words that follow a salutation or a first name
// without being part of a name: function words that open a sentence and a few
// nouns that German capitalizes.
var notNames = map[string]struct{}{
	"der": {}, "die": {}, "das": {}, "den": {}, "dem": {}, "des": {}, "ein": {}, "eine": {}, "einen": {},
	"einem": {}, "einer": {}, "und": {}, "oder": {}, "aber": {}, "wenn": {}, "dass": {}, "weil": {},
	"als": {}, "wie": {}, "wo": {}, "wer": {}, "was": {}, "wann": {}, "warum": {}, "wieso": {}, "ich": {},
	"du": {}, "er": {}, "sie": {}, "es": {}, "wir": {}, "ihr": {}, "mir": {}, "mich": {}, "dir": {},
	"dich": {}, "ihn": {}, "ihm": {}, "uns": {}, "euch": {}, "mein": {}, "dein": {}, "sein": {},
	"unser": {}, "im": {}, "am": {}, "an": {}, "in": {}, "auf": {}, "zu": {}, "zum": {}, "zur": {},
	"bei": {}, "mit": {}, "von": {}, "vor": {}, "nach": {}, "aus": {}, "für": {}, "gegen": {}, "ohne": {},
	"um": {}, "durch": {}, "über": {}, "unter": {}, "hat": {}, "ist": {}, "sind": {}, "war": {},
	"wird": {}, "nicht": {}, "auch": {}, "noch": {}, "nur": {}, "bitte": {}, "danke": {}, "ja": {},
	"nein": {}, "the": {}, "a": {}, "and": {}, "or": {}, "but": {}, "if": {}, "that": {}, "because": {},
	"how": {}, "where": {}, "who": {}, "what": {}, "when": {}, "why": {}, "i": {}, "you": {}, "he": {},
	"she": {}, "we": {}, "they": {}, "me": {}, "him": {}, "her": {}, "us": {}, "them": {}, "my": {},
	"your": {}, "his": {}, "our": {}, "their": {}, "is": {}, "are": {}, "were": {}, "will": {},
	"have": {}, "has": {}, "had": {}, "to": {}, "of": {}, "for": {}, "with": {}, "from": {}, "by": {},
	"on": {}, "at": {}, "not": {}, "no": {}, "yes": {}, "ok": {}, "please": {}, "thanks": {},
	"ober": {}, "gott": {}, "jesus": {}, "christus": {}, "himmel": {}, "ihre": {}, "euer": {},
	"support": {}, "team": {}, "service": {}, "kundenservice": {}, "kundendienst": {}, "customer": {},
	"sales": {}, "marketing": {}, "management": {}, "abteilung": {}, "geschäftsführung": {},
}

// particleSeqs are the lower case name particles that may stand between a
// given name and a family name, longest sequence first. A particle only
// counts when a capitalized word follows it.
var particleSeqs = [][]string{
	{"von", "und", "zu"}, {"von", "der"}, {"von", "den"}, {"von", "dem"}, {"van", "der"}, {"van", "den"},
	{"van", "de"}, {"van", "het"}, {"de", "la"}, {"de", "los"}, {"de", "las"},
	{"von"}, {"van"}, {"de"}, {"di"}, {"da"}, {"del"}, {"della"}, {"ten"}, {"ter"}, {"al"}, {"bin"},
	{"ibn"}, {"el"},
}

// cueKind says how much evidence a cue phrase gives.
type cueKind uint8

const (
	// cueStrong phrases announce a name: "mein Name ist", "my name is". One
	// capitalized word after them is enough.
	cueStrong cueKind = iota
	// cuePerson labels name a person: "Ansprechpartner:", "Kunde:". One
	// capitalized word after them is enough.
	cuePerson
	// cueGeneric labels often precede other text: "Name:", "Kontakt:". They
	// need a known name or two capitalized words.
	cueGeneric
	// cueWeak phrases are greetings and sign-offs: "Hallo", "Best regards".
	// The next word must be a known name.
	cueWeak
)

// cuePhrase is a name cue: lower case words, evidence level, whether a colon
// is required, whether a line break may follow and whether the cue is an
// abbreviation whose words are separated and followed by full stops.
type cuePhrase struct {
	words   []string
	kind    cueKind
	colon   bool
	newline bool
	abbr    bool
}

// cuePhrases lists the DE/EN cue phrases.
var cuePhrases = []cuePhrase{
	{words: []string{"mein", "name", "ist"}, kind: cueStrong},
	{words: []string{"ich", "heiße"}, kind: cueStrong},
	{words: []string{"ich", "heisse"}, kind: cueStrong},
	{words: []string{"my", "name", "is"}, kind: cueStrong},
	{words: []string{"vorname"}, kind: cueStrong, colon: true},
	{words: []string{"nachname"}, kind: cueStrong, colon: true},
	{words: []string{"familienname"}, kind: cueStrong, colon: true},
	{words: []string{"first", "name"}, kind: cueStrong, colon: true},
	{words: []string{"last", "name"}, kind: cueStrong, colon: true},
	{words: []string{"surname"}, kind: cueStrong, colon: true},
	{words: []string{"ansprechpartner"}, kind: cuePerson, colon: true},
	{words: []string{"ansprechpartnerin"}, kind: cuePerson, colon: true},
	{words: []string{"kunde"}, kind: cuePerson, colon: true},
	{words: []string{"kundin"}, kind: cuePerson, colon: true},
	{words: []string{"patient"}, kind: cuePerson, colon: true},
	{words: []string{"patientin"}, kind: cuePerson, colon: true},
	{words: []string{"absender"}, kind: cuePerson, colon: true},
	{words: []string{"absenderin"}, kind: cuePerson, colon: true},
	{words: []string{"empfänger"}, kind: cuePerson, colon: true},
	{words: []string{"empfängerin"}, kind: cuePerson, colon: true},
	{words: []string{"sachbearbeiter"}, kind: cuePerson, colon: true},
	{words: []string{"sachbearbeiterin"}, kind: cuePerson, colon: true},
	{words: []string{"contact", "person"}, kind: cuePerson, colon: true},
	{words: []string{"customer"}, kind: cuePerson, colon: true},
	{words: []string{"z", "hd"}, kind: cuePerson, abbr: true},
	{words: []string{"zu", "händen"}, kind: cuePerson},
	{words: []string{"gez"}, kind: cuePerson, abbr: true},
	{words: []string{"i", "a"}, kind: cuePerson, abbr: true},
	{words: []string{"name"}, kind: cueGeneric, colon: true},
	{words: []string{"kontakt"}, kind: cueGeneric, colon: true},
	{words: []string{"contact"}, kind: cueGeneric, colon: true},
	{words: []string{"ich", "bin"}, kind: cueWeak},
	{words: []string{"i'm"}, kind: cueWeak},
	{words: []string{"i", "am"}, kind: cueWeak},
	{words: []string{"this", "is"}, kind: cueWeak},
	{words: []string{"hallo"}, kind: cueWeak},
	{words: []string{"hi"}, kind: cueWeak},
	{words: []string{"hey"}, kind: cueWeak},
	{words: []string{"dear"}, kind: cueWeak},
	{words: []string{"liebe"}, kind: cueWeak},
	{words: []string{"lieber"}, kind: cueWeak},
	{words: []string{"mit", "freundlichen", "grüßen"}, kind: cueWeak, newline: true},
	{words: []string{"mit", "freundlichen", "grüssen"}, kind: cueWeak, newline: true},
	{words: []string{"freundliche", "grüße"}, kind: cueWeak, newline: true},
	{words: []string{"viele", "grüße"}, kind: cueWeak, newline: true},
	{words: []string{"beste", "grüße"}, kind: cueWeak, newline: true},
	{words: []string{"liebe", "grüße"}, kind: cueWeak, newline: true},
	{words: []string{"best", "regards"}, kind: cueWeak, newline: true},
	{words: []string{"kind", "regards"}, kind: cueWeak, newline: true},
	{words: []string{"regards"}, kind: cueWeak, newline: true},
	{words: []string{"sincerely"}, kind: cueWeak, newline: true},
	{words: []string{"cheers"}, kind: cueWeak, newline: true},
}

// cuesByFirstWord holds cuePhrases under their first word, each list in the
// order of cuePhrases, so that a word is compared only with the cues it can
// open.
var cuesByFirstWord = func() map[string][]cuePhrase {
	out := make(map[string][]cuePhrase)
	for _, cue := range cuePhrases {
		out[cue.words[0]] = append(out[cue.words[0]], cue)
	}
	return out
}()

// genericLocalParts are email local part words that carry no person name.
var genericLocalParts = map[string]struct{}{
	"info": {}, "kontakt": {}, "contact": {}, "support": {}, "admin": {}, "office": {}, "sales": {},
	"hello": {}, "hallo": {}, "team": {}, "noreply": {}, "no": {}, "reply": {}, "mail": {}, "service": {},
	"post": {}, "press": {}, "jobs": {}, "hr": {}, "billing": {}, "buchhaltung": {}, "vertrieb": {},
	"bewerbung": {}, "datenschutz": {}, "webmaster": {}, "postmaster": {}, "abuse": {}, "security": {},
	"mailer": {}, "daemon": {}, "newsletter": {}, "kundenservice": {}, "empfang": {}, "zentrale": {},
}

// NameDetector finds person names with rules that expand from an anchor:
// a salutation or title, a known given name, a cue phrase, or a name that an
// email address local part reveals. It never reports a capitalized word on
// its own, which keeps German noun capitalization from producing false
// matches. It is safe for concurrent use.
type NameDetector struct {
	core  *Lexicon
	extra *Lexicon
	// common holds the German core given names. A name on it that is also an
	// ordinary word ("Peter", "Anna") is still evidence on its own, because
	// its use as a given name is far more frequent than its other meanings.
	common *Lexicon
}

// NewNameDetector builds a NameDetector. The small embedded given name lists
// are always used as evidence; extra, usually GazetteerDetector.Lexicon, adds
// the selected large packs and may be nil.
func NewNameDetector(extra *Lexicon) (*NameDetector, error) {
	core := newLexicon()
	common := newLexicon()
	for _, path := range corePackPaths {
		f, err := embeddedPacks.Open(path)
		if err != nil {
			return nil, fmt.Errorf("pii: names: open %s: %w", path, err)
		}
		g, err := parseEmbeddedPack(f, path, path)
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("pii: names: %w", err)
		}
		core.add(g)
		if path == commonPackPath {
			common.add(g)
		}
	}
	return &NameDetector{core: core, extra: extra, common: common}, nil
}

// flags returns the combined lexicon flags of a folded word.
func (d *NameDetector) flags(folded string) lexFlags {
	return d.core.lookup(folded) | d.extra.lookup(folded)
}

// nameState is the working state of one Find call.
type nameState struct {
	d     *NameDetector
	text  string
	toks  []nameTok
	low   []string
	used  []bool
	spans []Span
	// seeds are the folded name words that propagate to other occurrences,
	// mapped to whether they may collide with ordinary words.
	seeds map[string]bool
	// emails are the byte ranges of email addresses, which are never scanned.
	// They are the ASCII addresses only, see asciiEmailRe: the rest of a longer
	// address is covered by its own finding, and reading it as text as well
	// keeps the names that begin there or lead into it.
	emails []window
}

// nameChunkBytes bounds the text one pass of the name rules handles. Longer
// texts are cut at whitespace into chunks, which caps the memory of the token
// lists. Seeds do not carry over between chunks, except around the cut points:
// a second pass over a window on both sides of every cut joins names that the
// cut split and carries seeds across it.
const nameChunkBytes = 1 << 20

// nameSeamBytes is the size of the window on each side of a cut point that the
// seam pass scans.
const nameSeamBytes = 4096

// nameLearner is implemented by detectors that learn name words in one place of
// a text and mark them in others. The views of an escaped text share what is
// learned, see findEscaped.
type nameLearner interface {
	// findLearning returns what Find returns and adds the words that text
	// teaches to learned.
	findLearning(text string, learned map[string]bool) []Span
	// findLearned returns the occurrences of the learned words in text.
	findLearned(text string, learned map[string]bool) []Span
}

// Find returns the person name spans of text. Spans never overlap.
func (d *NameDetector) Find(text string) ([]Span, error) {
	return d.findLearning(text, nil), nil
}

// findLearning implements nameLearner. learned may be nil.
func (d *NameDetector) findLearning(text string, learned map[string]bool) []Span {
	if len(text) <= nameChunkBytes {
		return d.findChunk(text, learned)
	}
	var all []Span
	for off := 0; off < len(text); {
		end := off + nameChunkBytes
		if end >= len(text) {
			end = len(text)
		} else {
			end = chunkEnd(text, off, end)
			lo := snapLeft(text, end-nameSeamBytes)
			hi := snapRight(text, end+nameSeamBytes)
			for _, s := range d.findChunk(text[lo:hi], learned) {
				all = append(all, Span{Start: s.Start + lo, End: s.End + lo, Type: s.Type})
			}
		}
		for _, s := range d.findChunk(text[off:end], learned) {
			all = append(all, Span{Start: s.Start + off, End: s.End + off, Type: s.Type})
		}
		off = end
	}
	return mergeSpans(nil, all)
}

// findLearned implements nameLearner.
func (d *NameDetector) findLearned(text string, learned map[string]bool) []Span {
	var out []Span
	for off := 0; off < len(text); {
		end := len(text)
		if end-off > nameChunkBytes {
			end = chunkEnd(text, off, off+nameChunkBytes)
		}
		if st := d.newNameState(text[off:end]); st != nil {
			st.seeds = learned
			st.scanEmails()
			st.propagate()
			for _, s := range st.spans {
				out = append(out, Span{Start: s.Start + off, End: s.End + off, Type: s.Type})
			}
		}
		off = end
	}
	return out
}

// chunkEnd returns a cut position at or before limit that follows a line
// break or a space, or limit itself at a rune start when the chunk has none.
func chunkEnd(text string, start, limit int) int {
	for i := limit; i > start+nameChunkBytes/2; i-- {
		if text[i-1] == '\n' || text[i-1] == ' ' {
			return i
		}
	}
	for limit > start && limit < len(text) && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return limit
}

// newNameState tokenizes text, or returns nil when it holds no words.
func (d *NameDetector) newNameState(text string) *nameState {
	toks := tokenizeWords(text)
	if len(toks) == 0 {
		return nil
	}
	st := &nameState{
		d:     d,
		text:  text,
		toks:  toks,
		low:   make([]string, len(toks)),
		used:  make([]bool, len(toks)),
		seeds: make(map[string]bool),
	}
	for i := range toks {
		if toks[i].numeric {
			continue
		}
		st.low[i] = lowerASCIIOrFold(text[toks[i].start:toks[i].end])
	}
	return st
}

// findChunk runs the name rules over one chunk of text. learned, when not nil,
// receives the words the chunk teaches.
func (d *NameDetector) findChunk(text string, learned map[string]bool) []Span {
	if len(text) < 4 {
		return nil
	}
	st := d.newNameState(text)
	if st == nil {
		return nil
	}
	st.scanEmails()
	st.applyTitles()
	st.applyCues()
	st.applyFirstNames()
	if learned != nil {
		maps.Copy(learned, st.seeds)
	}
	st.propagate()
	if len(st.spans) == 0 {
		return nil
	}
	return mergeSpans(nil, st.spans)
}

// scanEmails records email address ranges and seeds name words from local
// parts like "jens.schwarzkopf@", both of each address as a whole and of the
// ASCII addresses in it.
func (st *nameState) scanEmails() {
	all := findEmails(st.text)
	for i := 0; i < len(all); {
		// Addresses that touch are read as one stretch, as a single search
		// over the text would.
		first, start, end := all[i], all[i].start, all[i].end
		st.seedAddress(first)
		for i++; i < len(all) && all[i].start == end; i++ {
			end = all[i].end
			st.seedAddress(all[i])
		}
		from := len(st.emails)
		st.emails = asciiAddresses(st.emails, st.text, start, end)
		for _, w := range st.emails[from:] {
			// The same range as the address itself teaches nothing new.
			if w != first {
				st.seedAddress(w)
			}
		}
	}
}

// seedAddress seeds name words from the local part of the address at w.
func (st *nameState) seedAddress(w window) {
	local, _, _ := strings.Cut(st.text[w.start:w.end], "@")
	st.seedEmailLocal(local)
}

// seedEmailLocal splits a local part into words and, when one of them is a
// known given or family name, seeds every word of at least three letters.
func (st *nameState) seedEmailLocal(local string) {
	if i := strings.IndexByte(local, '+'); i >= 0 {
		local = local[:i]
	}
	parts := strings.FieldsFunc(strings.ToLower(local), func(r rune) bool {
		return r == '.' || r == '_' || r == '-'
	})
	if len(parts) < 2 {
		return
	}
	known := false
	words := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimRight(p, "0123456789")
		if utf8.RuneCountInString(p) < 2 {
			continue
		}
		if _, generic := genericLocalParts[p]; generic {
			continue
		}
		words = append(words, p)
		if st.d.flags(p)&(lexFirst|lexSurname) != 0 {
			known = true
		}
	}
	if !known || len(words) == 0 {
		return
	}
	for _, w := range words {
		if utf8.RuneCountInString(w) < 3 {
			continue
		}
		st.seeds[w] = true
		if v := umlautVariant(w); v != w {
			st.seeds[v] = true
		}
	}
}

// umlautVariant turns the ASCII transliterations ae, oe, ue back into
// umlauts, the form a name takes in running text.
func umlautVariant(w string) string {
	return umlautReplacer.Replace(w)
}

// umlautReplacer is built once; strings.Replacer is safe for concurrent use.
var umlautReplacer = strings.NewReplacer("ae", "ä", "oe", "ö", "ue", "ü")

// inEmail reports whether byte offset pos lies inside an email address.
func (st *nameState) inEmail(pos int) bool {
	// emails is sorted by start and its ranges do not overlap.
	i := sort.Search(len(st.emails), func(i int) bool { return st.emails[i].end > pos })
	return i < len(st.emails) && st.emails[i].start <= pos
}

// applyTitles finds salutations and titles followed by a name.
func (st *nameState) applyTitles() {
	for i := 0; i < len(st.toks); i++ {
		t := st.toks[i]
		if !t.capital || st.used[i] || st.inEmail(t.start) {
			continue
		}
		kind := titleWords[st.low[i]]
		if kind == titleNone || st.low[i] == "h" || st.low[i] == "c" {
			continue
		}
		last := i
		for chain := 1; chain < maxTitleChain; chain++ {
			nxt := last + 1
			if nxt >= len(st.toks) || !st.titleGap(last, nxt) || titleWords[st.low[nxt]] == titleNone {
				break
			}
			last = nxt
		}
		start := last + 1
		if start >= len(st.toks) || !st.nameGap(last, start) {
			continue
		}
		end, ok := st.parseName(start, t.allCaps, true)
		if !ok {
			continue
		}
		// MS, HR and similar acronyms without a full stop are salutations
		// only when a known name follows ("MS SQL Server" is not a name).
		if t.allCaps && t.runes < 4 && !st.followedByDot(i) {
			if p := st.nameStart(start); p < 0 || (!st.isFirstName(p) && !st.isStrongSurname(p)) {
				continue
			}
		}
		st.addSpan(start, end)
		i = end
	}
}

// followedByDot reports whether token i is directly followed by a full stop.
func (st *nameState) followedByDot(i int) bool {
	end := st.toks[i].end
	return end < len(st.text) && st.text[end] == '.'
}

// titleGap reports whether the text between two title tokens only holds
// spaces, full stops and hyphens (for example the ". " in "Dr. med." or the
// ".-" in "Dipl.-Ing.").
func (st *nameState) titleGap(a, b int) bool {
	gap := st.text[st.toks[a].end:st.toks[b].start]
	if len(gap) == 0 || len(gap) > 3 {
		return false
	}
	return strings.Trim(gap, " .-") == ""
}

// nameGap reports whether the text between a title or cue and the name only
// holds spaces and a full stop.
func (st *nameState) nameGap(a, b int) bool {
	gap := st.text[st.toks[a].end:st.toks[b].start]
	if len(gap) == 0 || len(gap) > 3 {
		return false
	}
	return strings.Trim(gap, " .") == ""
}

// singleSpace reports whether two tokens are separated by exactly one space.
func (st *nameState) singleSpace(a, b int) bool {
	return st.toks[b].start-st.toks[a].end == 1 && st.text[st.toks[a].end] == ' '
}

// particleLen returns the number of tokens of the name particle sequence that
// starts at token i, or 0.
func (st *nameState) particleLen(i int) int {
	for _, seq := range particleSeqs {
		if i+len(seq) > len(st.toks) {
			continue
		}
		ok := true
		for k, w := range seq {
			if st.low[i+k] != w || st.toks[i+k].capital || (k > 0 && !st.singleSpace(i+k-1, i+k)) {
				ok = false
				break
			}
		}
		if ok {
			return len(seq)
		}
	}
	return 0
}

// nameStart returns the index of the name word that follows the optional
// particles at token i, or -1 when the particles are not directly followed by
// a single spaced word.
func (st *nameState) nameStart(i int) int {
	p := st.particleLen(i)
	if p == 0 {
		return i
	}
	if i+p >= len(st.toks) || !st.singleSpace(i+p-1, i+p) {
		return -1
	}
	return i + p
}

// nameWord reports whether token i can be part of a name: capitalized, made
// of letters, and not a function word or a title.
func (st *nameState) nameWord(i int, allowCaps bool) bool {
	t := st.toks[i]
	if !t.capital || t.numeric || t.runes < 2 || (t.allCaps && !allowCaps) {
		return false
	}
	if _, stop := notNames[st.low[i]]; stop {
		return false
	}
	return titleWords[st.low[i]] == titleNone
}

// isFirstName reports whether token i is a known given name, including
// hyphenated compounds of given names such as "Anna-Lena".
func (st *nameState) isFirstName(i int) bool {
	f := st.d.flags(st.low[i])
	if f&lexFirst != 0 {
		return true
	}
	if !strings.Contains(st.low[i], "-") {
		return false
	}
	for _, p := range strings.Split(st.low[i], "-") {
		if p == "" || st.d.flags(p)&lexFirst == 0 {
			return false
		}
	}
	return true
}

// wordPrimaryNames are given names on the German core list whose everyday
// word reading is at least as common as the name reading: the month August,
// "Ernst" (earnest), "Frank" (frank), "Wolf", "Roman" (novel), "Mark"
// (currency), "Christian", "Max" (maximum), "Beat" (beat), "Else"
// (else), "Iris", "Jasmin", "Rosa" (pink), "Kai" (quay), "Marina" and "Pascal"
// (unit and language). They anchor a family name only next to a known family
// name. The other colliding core names ("Peter", "Anna", "Klaus", "Martin",
// "Tom", ...) are mostly used as given names and keep the exemption.
var wordPrimaryNames = map[string]struct{}{
	"august": {}, "beat": {}, "christian": {}, "else": {}, "ernst": {}, "frank": {}, "iris": {},
	"jasmin": {}, "kai": {}, "marina": {}, "mark": {}, "max": {}, "pascal": {}, "roman": {},
	"rosa": {}, "wolf": {},
}

// nounPhraseOpeners are the lower case words that open a noun phrase or a time
// expression. A capitalized pair right after one of them ("im August Termin",
// "der Ernst Lage") is a noun phrase, not a given name with a family name.
var nounPhraseOpeners = map[string]struct{}{
	"im": {}, "am": {}, "um": {}, "ab": {}, "bis": {}, "seit": {}, "ende": {}, "anfang": {}, "mitte": {},
	"der": {}, "die": {}, "das": {}, "den": {}, "dem": {}, "des": {}, "ein": {}, "eine": {}, "einen": {},
	"einem": {}, "einer": {}, "zum": {}, "zur": {}, "vom": {}, "beim": {}, "the": {}, "a": {}, "an": {},
	"in": {}, "on": {}, "of": {},
}

// firstNameCollides reports whether a known given name is also an ordinary
// word, so it is no evidence without a known family name next to it.
func (st *nameState) firstNameCollides(i int) bool {
	return st.d.flags(st.low[i])&lexFirstColl != 0
}

// collidingAnchor reports whether the colliding given name at token i may
// anchor a name without a known family name: it is on the German core list,
// it is not word-primary and no determiner, preposition or time word stands
// directly before it in the same sentence.
func (st *nameState) collidingAnchor(i int) bool {
	if st.d.common.lookup(st.low[i])&lexFirst == 0 {
		return false
	}
	if _, word := wordPrimaryNames[st.low[i]]; word {
		return false
	}
	if i > 0 && !strings.ContainsAny(st.text[st.toks[i-1].end:st.toks[i].start], ".?!:\n\r") {
		if _, opener := nounPhraseOpeners[st.low[i-1]]; opener {
			return false
		}
	}
	return true
}

// isSurname reports whether token i is a known family name.
func (st *nameState) isSurname(i int) bool {
	return st.d.flags(st.low[i])&lexSurname != 0
}

// isStrongSurname reports whether token i is a known family name that is not
// also an ordinary word.
func (st *nameState) isStrongSurname(i int) bool {
	f := st.d.flags(st.low[i])
	return f&lexSurname != 0 && f&lexSurnameColl == 0
}

// parseName reads a name that starts at token k: optional particles, one
// capitalized word, then further words while the previous word is a given
// name or the next word is a known family name. It returns the index of the
// last token. With greedy set, up to maxNameTokens capitalized words are
// taken without that evidence.
func (st *nameState) parseName(k int, allowCaps, greedy bool) (int, bool) {
	p := st.nameStart(k)
	if p < 0 || p >= len(st.toks) || !st.nameWord(p, allowCaps) {
		return 0, false
	}
	last := p
	count := p - k + 1
	for count < maxNameTokens {
		nxt := last + 1
		if nxt >= len(st.toks) || !st.singleSpace(last, nxt) {
			break
		}
		z := st.nameStart(nxt)
		if z < 0 || z >= len(st.toks) || !st.nameWord(z, allowCaps) {
			break
		}
		if greedy {
			// A known place right after a name ("Herr Meier Berlin") is
			// not part of it.
			if f := st.d.flags(st.low[z]); f&lexPlace != 0 && f&lexSurname == 0 {
				break
			}
		} else if !st.isFirstName(last) && !st.isStrongSurname(z) {
			break
		}
		count += z - last
		last = z
	}
	return last, true
}

// addSpan records tokens first..last as a NAME span and seeds propagation:
// every capitalized word of the span that is not an ordinary word or a place
// is looked for elsewhere in the text.
func (st *nameState) addSpan(first, last int) {
	st.addSpanSeeding(first, last, last)
}

// addSpanSeeding records tokens first..last as a NAME span like addSpan, but
// seeds propagation only from tokens first..seedLast. A name that rests on weak
// evidence passes its anchor as seedLast, so its other words do not mask every
// later occurrence of an ordinary word.
func (st *nameState) addSpanSeeding(first, last, seedLast int) {
	st.spans = append(st.spans, Span{Start: st.toks[first].start, End: st.toks[last].end, Type: "NAME"})
	for k := first; k <= last; k++ {
		st.used[k] = true
		if k > seedLast || st.toks[k].runes < 3 || !st.toks[k].capital {
			continue
		}
		if st.d.flags(st.low[k])&(lexFirstColl|lexSurnameColl|lexPlace) == 0 {
			st.seeds[st.low[k]] = false
		}
	}
}

// applyFirstNames finds a known given name followed by a capitalized word,
// separated by spaces or no-break spaces. The family name may be written in
// capitals. A given name that is also an ordinary word needs a known family
// name next to it, unless it is a name-primary core name (see
// collidingAnchor). Only a known family name seeds propagation: without one
// the second word is a guess and must not mask its other occurrences.
func (st *nameState) applyFirstNames() {
	for i := 0; i+1 < len(st.toks); i++ {
		t := st.toks[i]
		if st.used[i] || !t.capital || t.allCaps || t.numeric || t.runes < 3 || st.inEmail(t.start) {
			continue
		}
		if !st.isFirstName(i) || !st.nameWord(i, false) {
			continue
		}
		nxt := i + 1
		if !st.blankGap(i, nxt) {
			continue
		}
		z := st.nameStart(nxt)
		if z < 0 || z >= len(st.toks) || st.used[z] || st.attached(z) || st.inEmail(st.toks[z].start) {
			continue
		}
		shout := st.toks[z].allCaps
		if !st.nameWord(z, shout) || (shout && st.letterCount(z) < 4) {
			continue
		}
		strong := st.isStrongSurname(z)
		if st.firstNameCollides(i) && !strong && !st.collidingAnchor(i) {
			continue
		}
		end := z
		if !shout {
			var ok bool
			if end, ok = st.parseName(z, false, false); !ok {
				continue
			}
		}
		if strong {
			st.addSpan(i, end)
		} else {
			st.addSpanSeeding(i, end, -1)
		}
		i = end
	}
}

// blankGap reports whether tokens a and b are separated only by spaces and
// no-break spaces, at least one of them.
func (st *nameState) blankGap(a, b int) bool {
	gap := st.text[st.toks[a].end:st.toks[b].start]
	return gap != "" && strings.Trim(gap, " \u00a0") == ""
}

// letterCount returns the number of letters of token i.
func (st *nameState) letterCount(i int) int {
	n := 0
	for _, r := range st.text[st.toks[i].start:st.toks[i].end] {
		if unicode.IsLetter(r) {
			n++
		}
	}
	return n
}

// attached reports whether token i is glued to an email or web address: an at
// sign or a plus sign follows it, or a full stop and a letter, as in
// "mueller@example.com", "mueller+tag@example.com" or "Example.COM".
func (st *nameState) attached(i int) bool {
	rest := st.text[st.toks[i].end:]
	if rest == "" {
		return false
	}
	switch rest[0] {
	case '@', '+':
		return true
	case '.':
		r, _ := utf8.DecodeRuneInString(rest[1:])
		return unicode.IsLetter(r)
	}
	return false
}

// applyCues finds cue phrases followed by a name.
func (st *nameState) applyCues() {
	for i := 0; i < len(st.toks); i++ {
		for _, cue := range cuesByFirstWord[st.low[i]] {
			last, ok := st.matchCue(i, cue)
			if !ok {
				continue
			}
			if st.cueName(last, cue) {
				break
			}
		}
	}
}

// matchCue checks that the cue words start at token i and returns the index
// of the last cue token.
func (st *nameState) matchCue(i int, cue cuePhrase) (int, bool) {
	if i+len(cue.words) > len(st.toks) {
		return 0, false
	}
	for k, w := range cue.words {
		if st.low[i+k] != w {
			return 0, false
		}
		if k > 0 && st.toks[i+k].start-st.toks[i+k-1].end > 3 {
			return 0, false
		}
		if k > 0 {
			gap := st.text[st.toks[i+k-1].end:st.toks[i+k].start]
			if strings.Trim(gap, " .") != "" || (cue.abbr && !strings.Contains(gap, ".")) {
				return 0, false
			}
		}
	}
	return i + len(cue.words) - 1, true
}

// cueName reads the name that follows the cue ending at token last and
// records it when the cue's evidence level is met. It reports whether a span
// was added.
func (st *nameState) cueName(last int, cue cuePhrase) bool {
	pos := st.toks[last].end
	rest := st.text[pos:]
	sawColon := false
	skipped := 0
skip:
	for skipped < len(rest) {
		switch c := rest[skipped]; {
		case c == ':' && !sawColon:
			sawColon = true
		case c == ' ' || c == '\t':
		case c == ',' && cue.kind == cueWeak:
		case c == '.' && cue.abbr:
		case (c == '\n' || c == '\r') && cue.newline:
		default:
			break skip
		}
		skipped++
	}
	if cue.colon && !sawColon {
		return false
	}
	q := last + 1
	for q < len(st.toks) && st.toks[q].start < pos+skipped {
		q++
	}
	if q >= len(st.toks) || st.toks[q].start != pos+skipped || st.used[q] || st.inEmail(st.toks[q].start) {
		return false
	}
	if titleWords[st.low[q]] != titleNone {
		return false
	}
	// Names in capitals (a form field filled in upper case) are accepted
	// after the cues that announce a person, never after a generic label.
	caps := cue.kind == cueStrong || cue.kind == cuePerson
	end, ok := st.parseName(q, caps, cue.kind != cueWeak || cue.newline)
	if !ok {
		return false
	}
	switch cue.kind {
	case cueStrong, cuePerson:
	case cueGeneric:
		known := false
		for k := q; k <= end; k++ {
			known = known || st.knownName(k)
		}
		if !known {
			return false
		}
	case cueWeak:
		if !st.knownName(q) && (!cue.newline || end <= q || !st.endsLine(end)) {
			return false
		}
	}
	st.addSpan(q, end)
	return true
}

// endsLine reports whether token i is the last word of its line.
func (st *nameState) endsLine(i int) bool {
	rest := st.text[st.toks[i].end:]
	if rest == "" {
		return true
	}
	rest = strings.TrimLeft(rest, " \t")
	return rest == "" || rest[0] == '\n' || rest[0] == '\r'
}

// knownName reports whether token i is a known given or family name.
func (st *nameState) knownName(i int) bool {
	return st.isFirstName(i) || st.isSurname(i)
}

// propagate marks the other occurrences of seeded name words.
func (st *nameState) propagate() {
	if len(st.seeds) == 0 {
		return
	}
	prev := -1
	for i, t := range st.toks {
		if st.used[i] || !t.capital || t.numeric || t.runes < 3 || st.inEmail(t.start) {
			continue
		}
		if _, ok := st.seeds[st.low[i]]; !ok {
			continue
		}
		st.used[i] = true
		// Neighbouring seeded words ("Max Mustermann") form one span.
		if prev >= 0 && st.singleSpace(prev, i) {
			st.spans[len(st.spans)-1].End = t.end
		} else {
			st.spans = append(st.spans, Span{Start: t.start, End: t.end, Type: "NAME"})
		}
		prev = i
	}
}

// NameBased marks the detector as name-based, see IsNameBased.
func (d *NameDetector) NameBased() bool { return true }

// NameBased marks the detector as name-based, see IsNameBased.
func (d *GazetteerDetector) NameBased() bool { return true }

// nameBasedDetector is implemented by detectors whose matches are guesses
// about words in running text (names, places, organizations) rather than
// identifiers with a fixed format.
type nameBasedDetector interface {
	NameBased() bool
}

// IsNameBased reports whether d finds names, places or organizations by their
// wording instead of by an identifier format. Callers that scan text which is
// not the user's own prose, such as a model's reasoning output that is passed
// through verbatim, use it to run only the format-based detectors: name guesses
// there would corrupt text that is not personal data. The built-in
// NameDetector and GazetteerDetector are name-based; RulesDetector and
// RegexDetector are not.
func IsNameBased(d Detector) bool {
	nb, ok := d.(nameBasedDetector)
	return ok && nb.NameBased()
}
