package pii

import (
	"bytes"
	stdjson "encoding/json"
	"fmt"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// FieldNameError refuses a request because a field name holds personal data. A
// name cannot be rewritten. The error says where the name is, never what it
// is, since the name can itself be personal data.
type FieldNameError struct {
	// Position is the 1-based position of the top-level field in the body, or
	// 0 when the name is inside a JSON document held in a string.
	Position int
	// Nested reports a name inside that field rather than the field itself.
	Nested bool
}

// Error implements error.
func (e *FieldNameError) Error() string { return "pii: a field name was refused" }

// Location describes where the refused name is, for logs.
func (e *FieldNameError) Location() string {
	switch {
	case e.Position == 0:
		return "field inside a JSON string"
	case e.Nested:
		return fmt.Sprintf("nested field under top-level field #%d", e.Position)
	}
	return fmt.Sprintf("unknown top-level field #%d", e.Position)
}

// refusedName records the first field name a walker refused, so that the
// request's error can say where it is. The name stays in memory.
type refusedName struct {
	set  bool
	name string
}

func (r *refusedName) record(name string) {
	if !r.set {
		r.set, r.name = true, name
	}
}

// locate returns the error for the recorded name within body.
func (r *refusedName) locate(body []byte) *FieldNameError {
	dec := stdjson.NewDecoder(bytes.NewReader(body))
	if _, err := dec.Token(); err != nil {
		return &FieldNameError{}
	}
	for position := 1; dec.More(); position++ {
		key, err := dec.Token()
		if err != nil {
			break
		}
		if key == r.name {
			return &FieldNameError{Position: position}
		}
		var v any
		var raw stdjson.RawMessage
		if dec.Decode(&raw) != nil || jsonx.Unmarshal(raw, &v) != nil {
			break
		}
		if holdsName(v, r.name) {
			return &FieldNameError{Position: position, Nested: true}
		}
	}
	return &FieldNameError{}
}

// holdsName reports whether an object in v, at any depth, has a member name.
func holdsName(v any, name string) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if k == name || holdsName(child, name) {
				return true
			}
		}
	case []any:
		for _, child := range t {
			if holdsName(child, name) {
				return true
			}
		}
	}
	return false
}
