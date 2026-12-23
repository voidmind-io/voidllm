// Package storedtime defines the text format of stored timestamps. It is a
// leaf package, so that code outside the database layer can write the same
// format without depending on it.
package storedtime

import "time"

// Layout is the canonical format of a stored timestamp: UTC, second
// precision, ISO-8601 with a literal "Z" suffix, e.g. "2026-09-26T21:23:17Z".
const Layout = "2006-01-02T15:04:05Z"

// Format renders t in Layout. t is converted to UTC first.
func Format(t time.Time) string {
	return t.UTC().Format(Layout)
}
