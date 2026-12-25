package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	npmRegistry = "https://registry.npmjs.org/"
	swaggerLock = "https://raw.githubusercontent.com/swagger-api/swagger-ui/v%s/package-lock.json"
	// maxDownload bounds every download.
	maxDownload = 64 << 20
)

// cssBanner matches the banner a package leaves in compiled CSS.
var cssBanner = regexp.MustCompile(`/\*! ([a-z.]+) v([0-9]+\.[0-9]+\.[0-9]+) \|`)

// buildOnly are packages whose output is in the swagger-ui files although the
// size report of the bundle does not name them.
var buildOnly = []string{"tachyons-sass", "webpack"}

// supplements are the packages whose published archive has no license file,
// with the file in extra/npm that holds the text for exactly that version.
var supplements = map[string]string{
	"format@0.2.2":           "format.txt",
	"short-unique-id@5.3.2":  "short-unique-id.txt",
	"toggle-selection@1.0.6": "toggle-selection.txt",
}

// withSupplement returns the package with the text from dir, when its archive
// has no license file.
func withSupplement(p swaggerBundled, dir string) (swaggerBundled, error) {
	if slices.ContainsFunc(p.Files, func(f textFile) bool { return !isNotice(f.Name) }) {
		return p, nil
	}
	file, ok := supplements[p.Name+"@"+p.Version]
	if !ok {
		return p, fmt.Errorf("%s@%s: %w: add the text from the upstream repository to extra/npm and to supplements in refresh.go",
			p.Name, p.Version, errNoLicense)
	}
	data, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return p, fmt.Errorf("%s@%s: %w", p.Name, p.Version, err)
	}
	text, err := readText("LICENSE (from the upstream repository)", data)
	if err != nil {
		return p, fmt.Errorf("%s@%s: %s: %w", p.Name, p.Version, file, err)
	}
	p.Files = append(p.Files, text)
	return p, nil
}

// bundleNames returns the package names in the size report of the bundle, one
// "name: size" line each.
func bundleNames(report string) ([]string, error) {
	var names []string
	for line := range strings.SplitSeq(report, "\n") {
		if name, _, ok := strings.Cut(line, ": "); ok && name != "<self>" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, errors.New("the size report of the bundle names no packages")
	}
	return names, nil
}

// refreshSwagger recreates the file with the license texts of the packages
// inside the installed swagger-ui-dist. The package list comes from the size
// report its build writes, the versions from the lockfile of the swagger-ui
// release and the CSS banners, the texts from the npm registry. Texts that a
// published package lacks are read from extra/npm next to out, see supplements.
func refreshSwagger(ctx context.Context, ui, out string) error {
	if ui == "" {
		return errors.New("-ui is required")
	}
	dist := filepath.Join(ui, "node_modules", swaggerPackage)
	var manifest struct {
		Version string `json:"version"`
	}
	data, err := os.ReadFile(filepath.Join(dist, "package.json"))
	if err != nil {
		return fmt.Errorf("read swagger-ui-dist (run npm ci): %w", err)
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return fmt.Errorf("parse swagger-ui-dist package.json: %w", err)
	}
	report, err := os.ReadFile(filepath.Join(dist, "log.bundle-sizes.swagger-ui.txt"))
	if err != nil {
		return fmt.Errorf("read the size report of the bundle: %w", err)
	}
	css, err := os.ReadFile(filepath.Join(dist, "swagger-ui.css"))
	if err != nil {
		return fmt.Errorf("read swagger-ui.css: %w", err)
	}
	reported, err := bundleNames(string(report))
	if err != nil {
		return err
	}
	data, err = download(ctx, fmt.Sprintf(swaggerLock, manifest.Version))
	if err != nil {
		return err
	}
	var lock struct {
		Packages map[string]lockEntry `json:"packages"`
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return fmt.Errorf("parse the swagger-ui lockfile: %w", err)
	}

	wanted := map[string]map[string]bool{}
	for _, m := range cssBanner.FindAllStringSubmatch(string(css), -1) {
		wanted[m[1]] = map[string]bool{m[2]: true}
	}
	names := slices.Concat(buildOnly, reported)
	for _, name := range names {
		if wanted[name] != nil {
			continue
		}
		wanted[name] = map[string]bool{}
		for p, e := range lock.Packages {
			if !e.Dev && (p == "node_modules/"+name || strings.HasSuffix(p, "/node_modules/"+name)) {
				wanted[name][e.Version] = true
			}
		}
		// A polyfill the build injects is only a development dependency.
		if len(wanted[name]) == 0 {
			e, ok := lock.Packages["node_modules/"+name]
			if !ok {
				return fmt.Errorf("%s is in the bundle but not in the swagger-ui lockfile", name)
			}
			wanted[name][e.Version] = true
		}
	}

	texts := swaggerTexts{Version: manifest.Version}
	for name, versions := range wanted {
		for version := range versions {
			p, err := fetchPackage(ctx, name, version)
			if err != nil {
				return fmt.Errorf("%s@%s: %w", name, version, err)
			}
			p, err = withSupplement(p, filepath.Join(filepath.Dir(out), "npm"))
			if err != nil {
				return err
			}
			texts.Packages = append(texts.Packages, p)
		}
	}
	slices.SortFunc(texts.Packages, func(a, b swaggerBundled) int {
		return strings.Compare(a.Name+"@"+a.Version, b.Name+"@"+b.Version)
	})
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", " ")
	if err := encoder.Encode(texts); err != nil {
		return fmt.Errorf("encode swagger-ui texts: %w", err)
	}
	if err := os.WriteFile(out, buffer.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", out, err)
	}
	slog.LogAttrs(ctx, slog.LevelInfo, "wrote swagger-ui texts",
		slog.String("file", out), slog.Int("packages", len(texts.Packages)))
	return nil
}

// fetchPackage downloads one published npm package, verifies its checksum and
// returns its declared license and license files.
func fetchPackage(ctx context.Context, name, version string) (swaggerBundled, error) {
	p := swaggerBundled{Name: name, Version: version}
	data, err := download(ctx, npmRegistry+name+"/"+version)
	if err != nil {
		return p, err
	}
	var meta struct {
		License  json.RawMessage `json:"license"`
		Licenses []struct {
			Type string `json:"type"`
		} `json:"licenses"`
		Dist struct {
			Tarball   string `json:"tarball"`
			Integrity string `json:"integrity"`
		} `json:"dist"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return p, fmt.Errorf("parse registry record: %w", err)
	}
	// Old packages declare a list of objects instead of a string.
	if len(meta.License) > 0 {
		if err := json.Unmarshal(meta.License, &p.License); err != nil {
			return p, fmt.Errorf("parse declared license: %w", err)
		}
	} else if len(meta.Licenses) == 1 {
		p.License = meta.Licenses[0].Type
	}
	if !strings.HasPrefix(meta.Dist.Tarball, npmRegistry) {
		return p, fmt.Errorf("tarball is not on the npm registry")
	}
	archive, err := download(ctx, meta.Dist.Tarball)
	if err != nil {
		return p, err
	}
	sum := sha512.Sum512(archive)
	if meta.Dist.Integrity != "sha512-"+base64.StdEncoding.EncodeToString(sum[:]) {
		return p, fmt.Errorf("checksum of the tarball does not match")
	}
	p.Files, err = tarballLicenses(archive)
	return p, err
}

// tarballLicenses reads the license and notice files at the top of an npm
// tarball, and those in a license directory there. Nothing is written to disk.
func tarballLicenses(archive []byte) ([]textFile, error) {
	unzipped, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("open tarball: %w", err)
	}
	var files []textFile
	reader := tar.NewReader(io.LimitReader(unzipped, maxDownload))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tarball: %w", err)
		}
		// The first part is the package directory. Some packages keep their
		// texts in a directory of their own, such as LICENSES.
		_, name, _ := strings.Cut(header.Name, "/")
		top, rest, nested := strings.Cut(name, "/")
		if header.Typeflag != tar.TypeReg || !isLicenseFile(top) || (nested && strings.Contains(rest, "/")) {
			continue
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		file, err := readText(name, data)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	slices.SortFunc(files, func(a, b textFile) int { return strings.Compare(a.Name, b.Name) })
	return files, nil
}

// download fetches url.
func download(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", url, err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", url, err)
	}
	if response.StatusCode != http.StatusOK {
		err := fmt.Errorf("get %s: status %d", url, response.StatusCode)
		return nil, errors.Join(err, response.Body.Close())
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxDownload))
	if err = errors.Join(err, response.Body.Close()); err != nil {
		return nil, fmt.Errorf("get %s: %w", url, err)
	}
	return data, nil
}
