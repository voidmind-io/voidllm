package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

// apkPackage is one installed package of an Alpine base image.
type apkPackage struct {
	name    string
	version string
	license string
	origin  string
	commit  string
}

// readAPK reads the installed packages from an apk database.
func readAPK(file string) ([]apkPackage, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("open apk database: %w", err)
	}
	var packages []apkPackage
	var p apkPackage
	// seen says that the current record has at least one line.
	seen := false
	finish := func() error {
		if !seen {
			return nil
		}
		if p.name == "" {
			return errors.New("apk record without a package name")
		}
		licensed := slices.ContainsFunc(strings.Fields(p.license), func(id string) bool { return id != "AND" && id != "OR" })
		if p.version == "" || !licensed || p.origin == "" || p.commit == "" {
			return fmt.Errorf("apk package %s: incomplete record", p.name)
		}
		packages = append(packages, p)
		p, seen = apkPackage{}, false
		return nil
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 1<<20)
	for err == nil && scanner.Scan() {
		key, value, _ := strings.Cut(scanner.Text(), ":")
		seen = seen || key != ""
		switch key {
		case "P":
			p.name = value
		case "V":
			p.version = value
		case "L":
			p.license = value
		case "o":
			p.origin = value
		case "c":
			p.commit = value
		case "":
			err = finish()
		}
	}
	if err == nil {
		err = scanner.Err()
	}
	if err == nil {
		err = finish()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, fmt.Errorf("read apk database: %w", err)
	}
	if len(packages) == 0 {
		return nil, fmt.Errorf("apk database lists no packages")
	}
	slices.SortFunc(packages, func(a, b apkPackage) int { return strings.Compare(a.name, b.name) })
	return packages, nil
}

const (
	header = `THIRD PARTY NOTICES

This file lists the third-party software in this build of VoidLLM and
reproduces its license and notice texts. The licenses of VoidLLM are in the
LICENSE and LICENSE-ENTERPRISE files, notices for ported code and embedded
data are in the NOTICE file.
`
	rule = "================================================================================\n"
)

// render formats the components, each distinct text once, and the packages of
// a base image with their license texts. The result does not depend on the
// order of the components.
func render(components []component, packages []apkPackage, baseTexts []baseText) string {
	components = slices.Clone(components)
	slices.SortFunc(components, func(a, b component) int {
		if c := strings.Compare(a.section, b.section); c != 0 {
			return c
		}
		if c := strings.Compare(a.name, b.name); c != 0 {
			return c
		}
		return strings.Compare(a.version, b.version)
	})

	var out strings.Builder
	out.WriteString(header)
	var texts []string
	users := map[string][]string{}
	section := ""
	for _, c := range components {
		if c.section != section {
			section = c.section
			fmt.Fprintf(&out, "\n%s%s\n%s\n", rule, section, rule)
		}
		fmt.Fprintf(&out, "%s %s (%s)", c.name, c.version, c.license)
		if c.note != "" {
			fmt.Fprintf(&out, ", %s", c.note)
		}
		out.WriteString("\n")
		for _, f := range c.files {
			if users[f.Text] == nil {
				texts = append(texts, f.Text)
			}
			users[f.Text] = append(users[f.Text], fmt.Sprintf("%s %s: %s", c.name, c.version, f.Name))
		}
	}

	fmt.Fprintf(&out, "\n%sLicense and notice texts\n%s", rule, rule)
	for _, text := range texts {
		fmt.Fprintf(&out, "\n%sApplies to:\n", rule)
		for _, user := range users[text] {
			fmt.Fprintf(&out, "  %s\n", user)
		}
		fmt.Fprintf(&out, "%s\n%s\n", rule, text)
	}

	if len(packages) > 0 {
		fmt.Fprintf(&out, "\n%sPackages of the Alpine Linux base image\n%s\n", rule, rule)
		out.WriteString(`This image is based on Alpine Linux. The packages below are separate programs
under their own licenses. The source of each, with its build recipe and
patches, is at the address given; the recipe names the upstream source
archive.

`)
		for _, p := range packages {
			fmt.Fprintf(&out, "%s %s (%s)\n  https://gitlab.alpinelinux.org/alpine/aports/-/tree/%s/main/%s\n",
				p.name, p.version, p.license, p.commit, p.origin)
		}
		out.WriteString("\nThe license texts of these packages follow.\n")
		for _, t := range baseTexts {
			fmt.Fprintf(&out, "\n%sApplies to:\n", rule)
			for _, user := range t.users {
				fmt.Fprintf(&out, "  %s\n", user)
			}
			fmt.Fprintf(&out, "%s\n%s\n", rule, t.text)
		}
	}
	return out.String()
}
