package pii

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// ipv4Octet matches one dotted quad octet with value 0-255.
const ipv4Octet = `(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])`

// ipv4Re matches a dotted quad.
var ipv4Re = regexp.MustCompile(`\b` + ipv4Octet + `(?:\.` + ipv4Octet + `){3}\b`)

// appendIPCandidates adds IPv4 and IPv6 candidates for text.
func appendIPCandidates(cands []candidate, text string, order int, sc *scanState) []candidate {
	if strings.IndexByte(text, '.') < 0 {
		return appendIPv6Candidates(cands, text, order)
	}
	for _, w := range sc.digitWindows(1) {
		cands = appendIPv4Window(cands, text, w, order)
	}
	return appendIPv6Candidates(cands, text, order)
}

// appendIPv4Window adds the IPv4 candidates inside one window.
func appendIPv4Window(cands []candidate, text string, w window, order int) []candidate {
	for _, loc := range ipv4Re.FindAllStringIndex(text[w.start:w.end], -1) {
		start, end := loc[0]+w.start, loc[1]+w.start
		if start >= 2 && text[start-1] == '.' && text[start-2] >= '0' && text[start-2] <= '9' {
			continue
		}
		if end+1 < len(text) && text[end] == '.' && text[end+1] >= '0' && text[end+1] <= '9' {
			continue
		}
		if !ipv4Valid(text[start:end]) {
			continue
		}
		cands = append(cands, candidate{start: start, end: end, typ: "IP_ADDRESS", score: 0.9, order: order})
	}
	return cands
}

// appendIPv6Candidates scans maximal runs of hex digits and colons and keeps
// those that parse as an IPv6 address.
func appendIPv6Candidates(cands []candidate, text string, order int) []candidate {
	n := len(text)
	for i := 0; i < n; {
		if !isHexOrColon(text[i]) {
			i++
			continue
		}
		j := i
		colons := 0
		for j < n && isHexOrColon(text[j]) {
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
		if end-start > 1 && text[end-1] == ':' && text[end-2] != ':' {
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
		if !ipv6Valid(text[start:end]) {
			continue
		}
		cands = append(cands, candidate{start: start, end: end, typ: "IP_ADDRESS", score: 0.9, order: order})
	}
	return cands
}

func isHexOrColon(c byte) bool {
	return c == ':' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}
