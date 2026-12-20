package pii

import (
	"net/netip"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ipv4Octet matches one dotted quad octet with value 0-255.
const ipv4Octet = `(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])`

// ipv4Re matches a dotted quad.
var ipv4Re = regexp.MustCompile(`\b` + ipv4Octet + `(?:\.` + ipv4Octet + `){3}\b`)

// ipVersionCues mark a dotted quad as a version number, not an address.
var ipVersionCues = []string{"version", "release", "build", "semver", "revision", "assembly", "ver", "rev", "tag"}

// ipCues mark a private address as an address worth masking. Private ranges
// (RFC 1918) show up constantly in infrastructure text and are rarely personal,
// so they are masked only next to a cue word.
var ipCues = []string{
	"ip", "dns", "ssh", "ping", "host", "node", "from", "server", "adresse", "address", "gateway",
	"client", "endpoint", "verbindung", "connection", "connect", "login", "user",
}

// appendIPCandidates adds IPv4 and IPv6 candidates for text.
func appendIPCandidates(cands []candidate, text string, order int, sc *scanState) []candidate {
	if strings.IndexByte(text, '.') >= 0 {
		for _, w := range sc.digitWindows(1) {
			for _, loc := range ipv4Re.FindAllStringIndex(text[w.start:w.end], -1) {
				cands = appendIPv4(cands, text, loc[0]+w.start, loc[1]+w.start, order)
			}
		}
	}
	if strings.IndexByte(text, ':') >= 0 {
		cands = appendIPv6Candidates(cands, text, order)
	}
	return cands
}

// appendIPv4 adds a candidate for the dotted quad at [start, end) unless it is
// part of a longer dotted number, not a valid address, a version number, or a
// private address without a cue.
func appendIPv4(cands []candidate, text string, start, end, order int) []candidate {
	score, ok := ipv4Score(text, start, end)
	if !ok {
		return cands
	}
	return append(cands, candidate{start: start, end: end, typ: "IP_ADDRESS", score: score, order: order})
}

// ipv4Score returns the confidence of the dotted quad at [start, end).
func ipv4Score(text string, start, end int) (float64, bool) {
	if start >= 2 && text[start-1] == '.' && text[start-2] >= '0' && text[start-2] <= '9' {
		return 0, false
	}
	if end+1 < len(text) && text[end] == '.' && text[end+1] >= '0' && text[end+1] <= '9' {
		return 0, false
	}
	if !ipv4Valid(text[start:end]) {
		return 0, false
	}
	// A version cue drops the match unless an address cue is as close or
	// closer: "client IP: 8.8.4.4" after a "version" further back is an
	// address, "version 1.2.3.4" is not.
	words := contextTail(text, start)
	ver := cueDistanceIn(words, ipVersionCues)
	private := false
	if addr, err := netip.ParseAddr(text[start:end]); err == nil {
		private = addr.IsPrivate()
	}
	// The address cue list is only needed when a version cue competes or the
	// address is private.
	ip := -1
	if ver >= 0 || private {
		ip = cueDistanceIn(words, ipCues)
	}
	if ver >= 0 && (ip < 0 || ver < ip) {
		return 0, false
	}
	if private {
		if ip < 0 {
			return 0, false
		}
		return 0.5, true
	}
	return 0.9, true
}

// appendIPv6Candidates scans maximal runs of hex digits, colons and dots (an
// IPv4 tail such as in 64:ff9b::192.0.2.1) and keeps those that parse as an
// IPv6 address. A compressed address with only two colons (2001::1, fe80::1)
// must have a group of two or more hex characters and a digit, which keeps
// C++ scope operators such as A::B and Fa::Ca out.
func appendIPv6Candidates(cands []candidate, text string, order int) []candidate {
	n := len(text)
	for i := 0; i < n; {
		if !isIPv6Byte(text[i]) {
			i++
			continue
		}
		j := i
		colons := 0
		for j < n && isIPv6Byte(text[j]) {
			if text[j] == ':' {
				colons++
			}
			j++
		}
		start, end := i, j
		i = j
		if colons < 2 {
			continue
		}
		for end-start > 1 && (text[end-1] == '.' || (text[end-1] == ':' && text[end-2] != ':')) {
			end--
		}
		if start > 0 {
			if r, _ := utf8.DecodeLastRuneInString(text[:start]); wordRune(r) {
				continue
			}
		}
		if end < n {
			if r, _ := utf8.DecodeRuneInString(text[end:]); wordRune(r) {
				continue
			}
		}
		if !ipv6Valid(text[start:end]) || (colons == 2 && !compressedLooksLikeIP(text[start:end])) {
			continue
		}
		cands = append(cands, candidate{start: start, end: end, typ: "IP_ADDRESS", score: 0.9, order: order})
	}
	return cands
}

// compressedLooksLikeIP vets an address with two colons: it needs the :: form,
// a hex group of at least two characters and a digit somewhere.
func compressedLooksLikeIP(s string) bool {
	if !strings.Contains(s, "::") {
		return false
	}
	long, digit := false, false
	for _, g := range strings.Split(s, ":") {
		if len(g) >= 2 {
			long = true
		}
		if strings.ContainsAny(g, "0123456789") {
			digit = true
		}
	}
	return long && digit
}

func isIPv6Byte(c byte) bool {
	return c == ':' || c == '.' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}
