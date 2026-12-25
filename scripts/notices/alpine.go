package main

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

// errNoBaseText reports a package of the base image with a license for which
// no text is stored.
var errNoBaseText = errors.New("no license text stored for the base image package")

// alpineLicenses names the files below extra/alpine for licenses whose text is
// the same for every package.
var alpineLicenses = map[string][]string{
	"Apache-2.0":    {"openssl-LICENSE.txt"},
	"GPL-2.0-only":  {"GPL-2.0.txt"},
	"MPL-2.0":       {"MPL-2.0.txt"},
	"Public-Domain": {"tzdata-LICENSE.txt"},
}

// alpinePackageLicenses names the files for licenses whose text carries the
// copyright lines of one source package, keyed by origin and license. A new
// package under such a license fails the run until its text is added.
var alpinePackageLicenses = map[string][]string{
	"alpine-base/MIT":       {"alpine-MIT.txt"},
	"alpine-keys/MIT":       {"alpine-MIT.txt"},
	"ca-certificates/MIT":   {"ca-certificates-MIT.txt"},
	"musl/MIT":              {"musl-COPYRIGHT.txt"},
	"musl/BSD-2-Clause":     {"musl-utils-netbsd.txt"},
	"musl/GPL-2.0-or-later": {"musl-utils-iconv.txt", "GPL-2.0.txt"},
	"zlib/Zlib":             {"zlib-LICENSE.txt"},
}

// baseText is one stored text and the base image packages it applies to.
type baseText struct {
	text  string
	users []string
}

// baseImageTexts returns the license texts of the packages of the base image,
// each distinct text once, read from the extra directory of fsys.
func baseImageTexts(fsys fs.FS, packages []apkPackage) ([]baseText, error) {
	users := map[string][]string{}
	for _, p := range packages {
		for id := range strings.FieldsSeq(p.license) {
			if id == "AND" || id == "OR" {
				continue
			}
			files, ok := alpinePackageLicenses[p.origin+"/"+id]
			if !ok {
				files, ok = alpineLicenses[id]
			}
			if !ok {
				return nil, fmt.Errorf("apk package %s (origin %s): license %s: %w: add it to scripts/notices/extra/alpine and alpine.go",
					p.name, p.origin, id, errNoBaseText)
			}
			for _, file := range files {
				if user := p.name + " " + p.version; !slices.Contains(users[file], user) {
					users[file] = append(users[file], user)
				}
			}
		}
	}
	names := make([]string, 0, len(users))
	for name := range users {
		names = append(names, name)
	}
	slices.Sort(names)
	texts := make([]baseText, 0, len(names))
	for _, name := range names {
		data, err := fs.ReadFile(fsys, "extra/alpine/"+name)
		if err != nil {
			return nil, fmt.Errorf("base image text %s: %w", name, err)
		}
		file, err := readText(name, data)
		if err != nil {
			return nil, fmt.Errorf("base image text: %w", err)
		}
		texts = append(texts, baseText{text: file.Text, users: users[name]})
	}
	return texts, nil
}
