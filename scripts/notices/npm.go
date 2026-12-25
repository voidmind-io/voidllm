package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// bundled are development dependencies whose code or CSS the build copies into
// the output: the CSS reset and theme of Tailwind, and the runtime helpers of
// Vite and Rolldown.
var bundled = []string{"rolldown", "tailwindcss", "vite"}

// viteBundledMarker starts the part of the Vite license file that lists the
// dependencies of the Vite tool itself, which are not in the UI.
const viteBundledMarker = "\n# Licenses of bundled dependencies"

// swaggerPackage is the npm package that ships a prebuilt bundle.
const swaggerPackage = "swagger-ui-dist"

// swaggerFile is where the texts of the packages inside that bundle are kept,
// relative to the repository root.
const swaggerFile = "scripts/notices/extra/swagger-ui.json"

// lockEntry is the part of a package-lock.json entry that is used.
type lockEntry struct {
	Version string `json:"version"`
	// License is a string, but very old packages have a list here.
	License json.RawMessage `json:"license"`
	Dev     bool            `json:"dev"`
}

// swaggerTexts is the content of extra/swagger-ui.json.
type swaggerTexts struct {
	Version  string           `json:"swaggerUIDistVersion"`
	Packages []swaggerBundled `json:"packages"`
}

// swaggerBundled is one npm package inside the swagger-ui bundle.
type swaggerBundled struct {
	Name    string     `json:"name"`
	Version string     `json:"version"`
	License string     `json:"license"`
	Files   []textFile `json:"files"`
}

// readLock reads the packages of a package-lock.json, keyed by their path.
func readLock(file string) (map[string]lockEntry, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read lockfile: %w", err)
	}
	var lock struct {
		Packages map[string]lockEntry `json:"packages"`
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, fmt.Errorf("parse lockfile: %w", err)
	}
	if len(lock.Packages) == 0 {
		return nil, fmt.Errorf("lockfile lists no packages")
	}
	return lock.Packages, nil
}

// uiComponents returns the npm packages of the web UI: the production tree of
// the lockfile, the bundled development dependencies and, when the UI ships
// swagger-ui, the packages inside its bundle.
func uiComponents(ui string) ([]component, error) {
	lock, err := readLock(filepath.Join(ui, "package-lock.json"))
	if err != nil {
		return nil, err
	}
	var paths []string
	for p, e := range lock {
		if p != "" && !e.Dev {
			paths = append(paths, p)
		}
	}
	for _, name := range bundled {
		p := "node_modules/" + name
		e, ok := lock[p]
		if !ok {
			return nil, fmt.Errorf("%s is not in the lockfile: check the list of bundled packages", name)
		}
		if e.Dev {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)

	var components []component
	seen := map[string]bool{}
	swaggerVersion := ""
	for _, p := range paths {
		e := lock[p]
		name := p[strings.LastIndex(p, "node_modules/")+len("node_modules/"):]
		if name == swaggerPackage {
			swaggerVersion = e.Version
		}
		if seen[name+"@"+e.Version] {
			continue
		}
		seen[name+"@"+e.Version] = true
		files, err := licenseFiles(filepath.Join(ui, filepath.FromSlash(p)), []string{"."})
		if err != nil {
			return nil, fmt.Errorf("%s: %w (run npm ci)", name, err)
		}
		if name == "vite" {
			if files, err = cutVite(files); err != nil {
				return nil, err
			}
		}
		var license string
		if err := json.Unmarshal(e.License, &license); err != nil {
			return nil, fmt.Errorf("%s@%s: the lockfile declares no license expression: %w", name, e.Version, errNotAllowed)
		}
		c := component{section: sectionUI, name: name, version: e.Version, license: license, files: files}
		if err := checkComponent(c); err != nil {
			return nil, err
		}
		components = append(components, c)
	}
	if swaggerVersion == "" {
		return components, nil
	}

	data, err := extra.ReadFile("extra/swagger-ui.json")
	if err != nil {
		return nil, fmt.Errorf("read swagger-ui texts: %w", err)
	}
	inside, err := swaggerComponents(data, swaggerVersion)
	if err != nil {
		return nil, err
	}
	for _, c := range inside {
		if !seen[c.name+"@"+c.version] {
			components = append(components, c)
		}
	}
	return components, nil
}

// swaggerComponents returns the packages inside the swagger-ui bundle of the
// given version from the content of extra/swagger-ui.json.
func swaggerComponents(data []byte, version string) ([]component, error) {
	var texts swaggerTexts
	if err := json.Unmarshal(data, &texts); err != nil {
		return nil, fmt.Errorf("parse swagger-ui texts: %w", err)
	}
	if texts.Version != version {
		return nil, fmt.Errorf("swagger-ui-dist is %s, but %s belongs to %s: run \"go run ./scripts/notices -refresh-swagger -ui ui\" and commit the result",
			version, swaggerFile, texts.Version)
	}
	if len(texts.Packages) == 0 {
		return nil, fmt.Errorf("%s lists no packages", swaggerFile)
	}
	components := make([]component, 0, len(texts.Packages))
	for _, p := range texts.Packages {
		c := component{section: sectionUI, name: p.Name, version: p.Version, license: p.License, note: "inside " + swaggerPackage, files: p.Files}
		if err := checkComponent(c); err != nil {
			return nil, err
		}
		components = append(components, c)
	}
	return components, nil
}

// checkComponent checks that an npm package has license texts, none of them
// empty, an allowed declared license and a text of that license.
func checkComponent(c component) error {
	for _, f := range c.files {
		if strings.TrimSpace(f.Text) == "" {
			return fmt.Errorf("%s@%s: %s: %w", c.name, c.version, f.Name, errEmptyText)
		}
	}
	if !slices.ContainsFunc(c.files, func(f textFile) bool { return !isNotice(f.Name) }) {
		return fmt.Errorf("%s@%s: %w", c.name, c.version, errNoLicense)
	}
	if err := checkDeclared(c.name, c.license); err != nil {
		return err
	}
	return checkRecognized(c.name, c.license, c.files)
}

// cutVite keeps only the license of Vite itself.
func cutVite(files []textFile) ([]textFile, error) {
	for i, f := range files {
		if own, _, found := strings.Cut(f.Text, viteBundledMarker); found {
			files[i].Text = normalize(own)
			return files, nil
		}
	}
	return nil, fmt.Errorf("vite: the license file no longer has the expected layout")
}
