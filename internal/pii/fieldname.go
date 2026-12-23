package pii

import (
	"fmt"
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
	root, valid := requestDocument(body)
	if !valid || root[0] != '{' {
		return &FieldNameError{}
	}
	found := &FieldNameError{}
	position, done := 0, false
	eachMember(root, func(key, keyEnd, val, valEnd int) {
		if done {
			return
		}
		position++
		if name, ok := decodeString(root[key:keyEnd]); ok && name == r.name {
			found, done = &FieldNameError{Position: position}, true
		} else if holdsName(root[val:valEnd], r.name) {
			found, done = &FieldNameError{Position: position, Nested: true}, true
		}
	})
	return found
}

// holdsName reports whether an object in the value v, at any depth, has a
// member name.
func holdsName(v []byte, name string) bool {
	for i := 0; i < len(v); {
		if v[i] != '"' {
			i++
			continue
		}
		end := skipString(v, i)
		if next := skipSpace(v, end); next < len(v) && v[next] == ':' {
			if key, ok := decodeString(v[i:end]); ok && key == name {
				return true
			}
		}
		i = end
	}
	return false
}
