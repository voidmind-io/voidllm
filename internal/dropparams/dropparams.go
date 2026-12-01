// Package dropparams defines the fixed set of request parameters an operator
// may strip from a request body before it is forwarded to an upstream provider.
package dropparams

import (
	"fmt"
	"slices"
	"strings"
)

// allowed is the sorted allowlist of top-level request parameter names that
// may be configured in a model's drop_params list.
var allowed = []string{
	"frequency_penalty",
	"logit_bias",
	"logprobs",
	"n",
	"parallel_tool_calls",
	"presence_penalty",
	"seed",
	"stop",
	"temperature",
	"top_k",
	"top_logprobs",
	"top_p",
}

// Allowed returns a copy of the sorted allowlist of parameter names that may
// be configured in a model's drop_params list.
func Allowed() []string {
	return slices.Clone(allowed)
}

// Normalize trims and lowercases every name, rejects names that are not in
// the allowlist, removes duplicates and returns the result sorted. An empty or nil
// input yields an empty (non-nil) slice. The error names the first offending
// value.
func Normalize(names []string) ([]string, error) {
	out := make([]string, 0, len(names))
	for _, n := range names {
		v := strings.ToLower(strings.TrimSpace(n))
		if !slices.Contains(allowed, v) {
			return nil, fmt.Errorf("unknown drop_params value %q (allowed: %s)", n, strings.Join(allowed, ", "))
		}
		out = append(out, v)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// Join serialises a normalized list as a comma-separated string for storage.
func Join(names []string) string {
	return strings.Join(names, ",")
}

// Split parses a stored comma-separated list. An empty string yields nil.
func Split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}
