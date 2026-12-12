package db

import "strings"

// inListChunkSize bounds how many values one IN (...) list carries. It stays
// far below the bind-parameter limits of both SQLite (32766) and PostgreSQL
// (65535) so a batched lookup never fails on a large ID list.
const inListChunkSize = 500

// chunkStrings splits values into consecutive slices of at most size elements.
// It returns nil for an empty input and never returns an empty chunk.
func chunkStrings(values []string, size int) [][]string {
	var chunks [][]string
	for start := 0; start < len(values); start += size {
		end := min(start+size, len(values))
		chunks = append(chunks, values[start:end])
	}
	return chunks
}

// inList renders the placeholders for an IN (...) list over values, numbered
// from first, and returns them joined together with the matching argument
// slice. Values are always bound as parameters, never concatenated.
func (d *DB) inList(values []string, first int) (string, []any) {
	placeholders := make([]string, len(values))
	args := make([]any, len(values))
	for i, v := range values {
		placeholders[i] = d.dialect.Placeholder(first + i)
		args[i] = v
	}
	return strings.Join(placeholders, ", "), args
}
