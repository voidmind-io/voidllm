package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// allowed lists the licenses that need no exception.
var allowed = []string{"MIT", "ISC", "BSD-2-Clause", "BSD-3-Clause", "Apache-2.0"}

// exception widens the rules for one Go module or npm package.
type exception struct {
	// allow lists licenses accepted in addition to the allowed list.
	allow []string
	// skip lists license files that do not cover anything in an artifact.
	skip []string
	// verbatim lists files that are copied into the notices without being
	// classified, because they describe other components as well.
	verbatim []string
}

// exceptions are keyed by Go module path or npm package name.
var exceptions = map[string]exception{
	// Ported code in the licenses directory is under the Boost license.
	"github.com/bytedance/sonic": {allow: []string{"BSL-1.0"}},
	// The logo of the project is not compiled.
	"modernc.org/memory": {skip: []string{"LICENSE-LOGO"}},
	// SQLite itself is in the public domain.
	// The third party file is a report over the whole repository, including
	// MPL test dependencies that are not compiled into anything.
	"modernc.org/sqlite": {allow: []string{"public-domain"}, verbatim: []string{"LICENSE-3RD-PARTY.md"}},
	// Packages inside the swagger-ui bundle.
	"tslib":     {allow: []string{"0BSD"}},
	"zenscroll": {allow: []string{"Unlicense"}},
}

var (
	// errNoLicense reports a component without a license text.
	errNoLicense = errors.New("no license text")
	// errUnknownLicense reports a license text that is not recognized.
	errUnknownLicense = errors.New("license text not recognized")
	// errNotAllowed reports a license that is not on the allowed list.
	errNotAllowed = errors.New("license not allowed")
)

// detect returns the licenses whose wording occurs in text. A text without any
// known wording gives an empty result; nothing is guessed from names or titles.
func detect(text string) []string {
	t := strings.Join(strings.Fields(strings.ToLower(text)), " ")
	has := func(phrases ...string) bool {
		return slices.ContainsFunc(phrases, func(p string) bool { return strings.Contains(t, p) })
	}
	var found []string
	add := func(id string, ok bool) {
		if ok {
			found = append(found, id)
		}
	}

	add("Apache-2.0", has("licensed under the apache license, version 2.0") ||
		(has("apache license") && has("version 2.0, january 2004")))
	add("MIT", has("permission is hereby granted, free of charge, to any person obtaining"))
	if has("permission to use, copy, modify, and/or distribute this software for any purpose",
		"permission to use, copy, modify, and distribute this software for any purpose") {
		if has("provided that the above copyright notice") {
			found = append(found, "ISC")
		} else {
			found = append(found, "0BSD")
		}
	}
	if has("redistribution and use in source and binary forms") {
		switch {
		case has("all advertising materials"):
			found = append(found, "BSD-4-Clause")
		case has("neither the name", "nor the names of", "endorse or promote"):
			found = append(found, "BSD-3-Clause")
		default:
			found = append(found, "BSD-2-Clause")
		}
	}
	add("BSL-1.0", has("boost software license"))
	add("public-domain", has("sqlite is public domain"))
	add("Unlicense", has("this is free and unencumbered software released into the public domain"))
	add("CC0-1.0", has("cc0 1.0 universal"))
	add("GPL", has("gnu general public license", "gnu lesser general public", "gnu affero general public"))
	add("MPL", has("mozilla public license"))
	add("EPL", has("eclipse public license"))
	add("CDDL", has("common development and distribution license"))
	add("SSPL", has("server side public license"))
	add("BUSL", has("business source license"))
	add("Commons-Clause", has("commons clause"))
	add("CC-BY", has("creative commons attribution"))
	slices.Sort(found)
	return found
}

// permitted reports whether the license id may be used by the named package.
func permitted(name, id string) bool {
	return slices.Contains(allowed, id) || slices.Contains(exceptions[name].allow, id)
}

// classifyTexts recognizes the license files of a Go module and returns the
// license expression of the module. NOTICE files are not license texts.
func classifyTexts(name string, files []textFile) (string, error) {
	var licenses []string
	hasRoot := false
	for _, f := range files {
		if isNotice(f.Name) || slices.Contains(exceptions[name].verbatim, f.Name) {
			continue
		}
		found := detect(f.Text)
		if len(found) == 0 {
			return "", fmt.Errorf("%s: %s: %w", name, f.Name, errUnknownLicense)
		}
		for _, id := range found {
			if !permitted(name, id) {
				return "", fmt.Errorf("%s: %s: %s: %w", name, f.Name, id, errNotAllowed)
			}
		}
		if !strings.Contains(f.Name, "/") {
			hasRoot = true
		}
		licenses = append(licenses, found...)
	}
	if !hasRoot {
		return "", fmt.Errorf("%s: %w", name, errNoLicense)
	}
	slices.Sort(licenses)
	return strings.Join(slices.Compact(licenses), " AND "), nil
}

// declaredLicenses splits the license expression an npm package declares into
// its alternatives (OR), each a list of licenses (AND). The expression may be
// in one pair of parentheses; other parentheses, empty parts and other
// operators are errors.
func declaredLicenses(expression string) ([][]string, error) {
	inner := expression
	if len(inner) > 1 && inner[0] == '(' && inner[len(inner)-1] == ')' {
		inner = inner[1 : len(inner)-1]
	}
	var alternatives [][]string
	for alternative := range strings.SplitSeq(inner, " OR ") {
		ids := strings.Split(alternative, " AND ")
		for _, id := range ids {
			if id == "" || strings.ContainsAny(id, "() \t") {
				return nil, fmt.Errorf("license expression %q: %w", expression, errNotAllowed)
			}
		}
		alternatives = append(alternatives, ids)
	}
	return alternatives, nil
}

// checkDeclared checks that one alternative of the declared license expression
// consists of allowed licenses only.
func checkDeclared(name, expression string) error {
	alternatives, err := declaredLicenses(expression)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	for _, ids := range alternatives {
		if !slices.ContainsFunc(ids, func(id string) bool { return !permitted(name, id) }) {
			return nil
		}
	}
	return fmt.Errorf("%s: declared license %q: %w", name, expression, errNotAllowed)
}

// checkRecognized checks that at least one license file of a package has the
// wording of a license the package declares.
func checkRecognized(name, expression string, files []textFile) error {
	alternatives, err := declaredLicenses(expression)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	declared := slices.Concat(alternatives...)
	for _, f := range files {
		if isNotice(f.Name) {
			continue
		}
		if slices.ContainsFunc(detect(f.Text), func(id string) bool { return slices.Contains(declared, id) }) {
			return nil
		}
	}
	return fmt.Errorf("%s: no text is the declared license %q: %w", name, expression, errUnknownLicense)
}

// isNotice reports whether a file name is a NOTICE file.
func isNotice(name string) bool {
	base := name[strings.LastIndex(name, "/")+1:]
	return strings.HasPrefix(strings.ToUpper(base), "NOTICE")
}
