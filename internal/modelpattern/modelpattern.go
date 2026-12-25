// Package modelpattern implements wildcard model entries. A pattern entry is a
// model name that ends with a single "*" (for example "claude-*"). It matches
// every requested model id that starts with the text before the "*".
package modelpattern

import (
	"errors"
	"fmt"
	"strings"
)

// Wildcard is the character that marks a pattern entry when it ends a name.
const Wildcard = "*"

// MaxIDLength is the longest model id a pattern is applied to.
const MaxIDLength = 128

// ErrInvalidPattern is returned when a model name contains "*" anywhere but
// at its end, more than once, or characters outside the model id charset.
var ErrInvalidPattern = errors.New("invalid model pattern")

// IsPattern reports whether name is a pattern entry name: it ends with "*".
// A name containing "*" elsewhere is not valid; see Validate.
func IsPattern(name string) bool {
	return strings.HasSuffix(name, Wildcard)
}

// ContainsWildcard reports whether name contains "*" at any position.
func ContainsWildcard(name string) bool {
	return strings.Contains(name, Wildcard)
}

// Validate checks that name is a well-formed model name: either a plain name
// without "*", or a pattern with exactly one trailing "*" whose prefix only
// uses characters of the model id charset.
func Validate(name string) error {
	if !ContainsWildcard(name) {
		return nil
	}
	if strings.Count(name, Wildcard) != 1 || !strings.HasSuffix(name, Wildcard) {
		return fmt.Errorf("%w: %q may only contain a single trailing %q", ErrInvalidPattern, name, Wildcard)
	}
	prefix := strings.TrimSuffix(name, Wildcard)
	if len(prefix) >= MaxIDLength {
		return fmt.Errorf("%w: %q is too long", ErrInvalidPattern, name)
	}
	if !validChars(prefix) {
		return fmt.Errorf("%w: %q contains characters outside A-Z a-z 0-9 . _ : / @ -", ErrInvalidPattern, name)
	}
	return nil
}

// ValidID reports whether id is acceptable as a requested model id for a
// pattern match: 1 to MaxIDLength characters of A-Z a-z 0-9 . _ : / @ -,
// with no "." or ".." between slashes. The id can become part of the upstream
// URL path, where such a segment would lead away from it.
func ValidID(id string) bool {
	if !hasIDShape(id) {
		return false
	}
	for segment := range strings.SplitSeq(id, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// hasIDShape reports whether id has the length and characters of a model id.
func hasIDShape(id string) bool {
	return id != "" && len(id) <= MaxIDLength && validChars(id)
}

func validChars(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		switch {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		case b == '.', b == '_', b == ':', b == '/', b == '@', b == '-':
		default:
			return false
		}
	}
	return true
}

// Prefix returns the text before the trailing "*" of pattern.
func Prefix(pattern string) string {
	return strings.TrimSuffix(pattern, Wildcard)
}

// Match reports whether the pattern entry name matches id. It is false when
// pattern is not a pattern name or id is not a valid model id.
func Match(pattern, id string) bool {
	return ValidID(id) && Grants(pattern, id)
}

// Grants reports whether the pattern entry of an allowlist grants name. Unlike
// Match it accepts "." and ".." segments, because name can be the exact name of
// a configured entry; a requested id is checked where it is resolved.
func Grants(pattern, name string) bool {
	return IsPattern(pattern) && hasIDShape(name) && strings.HasPrefix(name, Prefix(pattern))
}

// Longest returns the longest pattern in patterns that matches id. Ties
// cannot occur between distinct names of the same prefix length because their
// prefixes would be equal. It returns false when none matches.
func Longest(patterns []string, id string) (string, bool) {
	if !ValidID(id) {
		return "", false
	}
	best := ""
	found := false
	for _, p := range patterns {
		if !IsPattern(p) || !strings.HasPrefix(id, Prefix(p)) {
			continue
		}
		if !found || len(p) > len(best) {
			best, found = p, true
		}
	}
	return best, found
}

// AllowedProvider reports whether a provider can serve a pattern entry. The
// requested model id is sent upstream as is, so providers that derive the
// upstream model from other settings (bedrock, azure) are excluded.
func AllowedProvider(provider string) bool {
	switch provider {
	case "openai", "anthropic", "gemini", "vertex", "vllm", "ollama", "custom":
		return true
	}
	return false
}

// Covered reports whether name is granted by the allowlist: it is listed
// itself, or the list contains a pattern entry that matches it. isPattern tells
// whether a listed name is a pattern entry; a name that only ends with "*" but
// is not one is an exact name. When name is a pattern entry, a listed pattern
// covers it when its prefix is a prefix of name's.
func Covered(allowlist []string, name string, isPattern func(string) bool) bool {
	namePattern := IsPattern(name) && isPattern(name)
	for _, entry := range allowlist {
		if entry == name {
			return true
		}
		if !IsPattern(entry) || !isPattern(entry) {
			continue
		}
		if namePattern {
			if strings.HasPrefix(Prefix(name), Prefix(entry)) {
				return true
			}
			continue
		}
		if Grants(entry, name) {
			return true
		}
	}
	return false
}

// IsValidPattern reports whether name is a well-formed pattern entry name:
// exactly one "*", at the end, with a prefix from the model id charset. It is
// the single check used by config, the Admin API and the runtime.
func IsValidPattern(name string) bool {
	return IsPattern(name) && Validate(name) == nil
}
