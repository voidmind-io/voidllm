package pii

import (
	stdjson "encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/bytedance/sonic/ast"
)

// ErrTokenInput is returned when a request holds token ids or embeddings where
// text is expected. Both can be turned back into the text they stand for, and
// the detectors cannot read them, so such a request is never anonymized.
var ErrTokenInput = errors.New("pii: token ids cannot be anonymized")

// NodeKind is the JSON type of a Node.
type NodeKind uint8

// The JSON types of a Node.
const (
	NodeNull NodeKind = iota
	NodeBool
	NodeNumber
	NodeString
	NodeArray
	NodeObject
)

// Node is one value of a parsed request body.
type Node struct {
	// Kind is the JSON type.
	Kind NodeKind
	// Text is the decoded value of a string.
	Text string
	// Keys are the member names of an object, in document order and with
	// repeated names kept.
	Keys []string
	// Values are the member values of an object, aligned with Keys, or the
	// elements of an array.
	Values []Node
}

// Member returns the value of the last member named exactly key, the one a
// decoder keeps, or nil when n has none.
func (n *Node) Member(key string) *Node {
	for i := len(n.Keys) - 1; i >= 0; i-- {
		if n.Keys[i] == key {
			return &n.Values[i]
		}
	}
	return nil
}

// Ambiguous reports whether decoders can disagree about which member of n is
// one of the watched ones: a watched name that occurs twice, or a name that
// equals it only when letter case is ignored.
func (n *Node) Ambiguous(watch ...string) bool {
	for _, w := range watch {
		seen := false
		for _, key := range n.Keys {
			if !strings.EqualFold(key, w) {
				continue
			}
			if key != w || seen {
				return true
			}
			seen = true
		}
	}
	return false
}

// Document is a request body parsed in one pass.
type Document struct {
	// Root is the top-level value.
	Root Node
	// DuplicateKeys reports whether an object at any depth repeats a name.
	DuplicateKeys bool
}

// maxDocumentDepth bounds the nesting of a parsed body.
const maxDocumentDepth = 1000

// errDocument is the fixed error of ParseDocument. Decoder errors can quote the
// body and are never passed on.
var errDocument = errors.New("pii: request body could not be parsed")

// ParseDocument parses body once into a tree. It fails on malformed JSON and on
// nesting beyond maxDocumentDepth. It does not look past the first value, so a
// caller that forwards body must have validated it.
func ParseDocument(body []byte) (*Document, error) {
	b := documentBuilder{stack: make([]Node, 0, 8)}
	// The root is collected as the only element of a pseudo array.
	b.stack = append(b.stack, Node{Kind: NodeArray})
	if err := ast.Preorder(string(body), &b, &ast.VisitorOptions{OnlyNumber: true}); err != nil {
		return nil, errDocument
	}
	if len(b.stack) != 1 || len(b.stack[0].Values) != 1 {
		return nil, errDocument
	}
	return &Document{Root: b.stack[0].Values[0], DuplicateKeys: b.duplicate}, nil
}

// documentBuilder is the ast.Visitor that builds a Document. stack holds the
// containers that are still open.
type documentBuilder struct {
	stack     []Node
	duplicate bool
}

func (b *documentBuilder) add(n Node) error {
	top := &b.stack[len(b.stack)-1]
	top.Values = append(top.Values, n)
	return nil
}

func (b *documentBuilder) open(kind NodeKind) error {
	if len(b.stack) > maxDocumentDepth {
		return errDocument
	}
	b.stack = append(b.stack, Node{Kind: kind})
	return nil
}

func (b *documentBuilder) close() error {
	n := b.stack[len(b.stack)-1]
	b.stack = b.stack[:len(b.stack)-1]
	return b.add(n)
}

// OnNull implements ast.Visitor.
func (b *documentBuilder) OnNull() error { return b.add(Node{Kind: NodeNull}) }

// OnBool implements ast.Visitor.
func (b *documentBuilder) OnBool(bool) error { return b.add(Node{Kind: NodeBool}) }

// OnString implements ast.Visitor.
func (b *documentBuilder) OnString(v string) error { return b.add(Node{Kind: NodeString, Text: v}) }

// OnInt64 implements ast.Visitor.
func (b *documentBuilder) OnInt64(int64, stdjson.Number) error { return b.add(Node{Kind: NodeNumber}) }

// OnFloat64 implements ast.Visitor.
func (b *documentBuilder) OnFloat64(float64, stdjson.Number) error {
	return b.add(Node{Kind: NodeNumber})
}

// OnObjectBegin implements ast.Visitor.
func (b *documentBuilder) OnObjectBegin(int) error { return b.open(NodeObject) }

// OnObjectKey implements ast.Visitor.
func (b *documentBuilder) OnObjectKey(key string) error {
	// Decoders replace each invalid byte, which can make two names equal.
	if !utf8.ValidString(key) {
		key = string([]rune(key))
	}
	top := &b.stack[len(b.stack)-1]
	top.Keys = append(top.Keys, key)
	return nil
}

// OnObjectEnd implements ast.Visitor.
func (b *documentBuilder) OnObjectEnd() error {
	b.duplicate = b.duplicate || repeats(b.stack[len(b.stack)-1].Keys)
	return b.close()
}

// OnArrayBegin implements ast.Visitor.
func (b *documentBuilder) OnArrayBegin(int) error { return b.open(NodeArray) }

// OnArrayEnd implements ast.Visitor.
func (b *documentBuilder) OnArrayEnd() error { return b.close() }

// maxLinearKeys is the largest object whose names are compared pairwise.
const maxLinearKeys = 12

// repeats reports whether keys holds a name twice.
func repeats(keys []string) bool {
	if len(keys) <= maxLinearKeys {
		for i := 1; i < len(keys); i++ {
			for j := range i {
				if keys[i] == keys[j] {
					return true
				}
			}
		}
		return false
	}
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		if _, ok := seen[key]; ok {
			return true
		}
		seen[key] = struct{}{}
	}
	return false
}
