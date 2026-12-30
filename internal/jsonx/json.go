// Package jsonx provides JSON encoding and decoding backed by sonic (SIMD-accelerated).
// It re-exports sonic's functions under the same names as encoding/json and adds
// RawMessage as a type alias so callers need only one import.
package jsonx

import (
	stdjson "encoding/json"
	"io"
	stdutf8 "unicode/utf8"

	"github.com/bytedance/sonic"
	"github.com/bytedance/sonic/utf8"
)

// ConfigStd matches encoding/json behavior: HTML escaping, sorted map keys,
// and UTF-8 validation enabled. This is the safest default for a proxy that
// forwards user-controlled content.
var cfg = sonic.ConfigStd

// Marshal returns the JSON encoding of v.
var Marshal = cfg.Marshal

// Unmarshal parses the JSON-encoded data and stores the result in v. Each
// byte that is not valid UTF-8 is read as U+FFFD, on every platform.
func Unmarshal(data []byte, v any) error {
	return cfg.Unmarshal(ValidUTF8(data), v)
}

// ValidUTF8 returns data itself when it is valid UTF-8, else a corrected copy.
// The library has decoders that only handle valid input correctly (the default
// on arm64, and on amd64 with SONIC_USE_OPTDEC), so the correction happens
// here. A caller that forwards a document it has read uses it to forward the
// text that was read.
func ValidUTF8(data []byte) []byte {
	// The library's check is the one its decoders go by. Its own correction is
	// not available on every platform.
	if utf8.Validate(data) {
		return data
	}
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); {
		r, n := stdutf8.DecodeRune(data[i:])
		if r == stdutf8.RuneError && n == 1 {
			out = stdutf8.AppendRune(out, stdutf8.RuneError)
		} else {
			out = append(out, data[i:i+n]...)
		}
		i += n
	}
	return out
}

// MarshalIndent is like Marshal but applies Indent to format the output.
var MarshalIndent = cfg.MarshalIndent

// Valid reports whether data is a valid JSON encoding.
var Valid = sonic.Valid // Valid is stateless, no config needed

// RawMessage is a raw encoded JSON value. It is compatible with encoding/json.RawMessage.
type RawMessage = stdjson.RawMessage

// NewDecoder returns a new streaming JSON decoder that reads from r.
// Falls back to stdlib for streaming — sonic's Decoder has a different interface.
// Unlike Unmarshal it does not correct invalid UTF-8 first: what that reads as
// is up to the standard library.
func NewDecoder(r io.Reader) *stdjson.Decoder {
	return stdjson.NewDecoder(r)
}
