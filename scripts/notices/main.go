// Command notices writes THIRD_PARTY_NOTICES, the license and notice texts of
// the third-party code that one build artifact of VoidLLM contains.
//
// Run it from the repository root, with the platform, build tags and CGO
// setting of the build it describes:
//
//	go run ./scripts/notices -platforms linux/amd64 -ui ui -o THIRD_PARTY_NOTICES ./cmd/voidllm
//	go run ./scripts/notices -dir ner -platforms linux/amd64 -tags ORT -cgo -o THIRD_PARTY_NOTICES ./cmd/voidllm-ner
//
// It reads the module cache, the Go installation and ui/node_modules and
// needs no network. It fails when a component has no license text or a license
// that is not allowed; see licenses.go.
//
// The swagger-ui-dist package is one prebuilt bundle of many npm packages that
// are not installed with it. Their texts are committed in extra/swagger-ui.json.
// After an update of swagger-ui-dist, recreate that file (this needs network):
//
//	go run ./scripts/notices -refresh-swagger -ui ui
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
)

// Sections of the notices file.
const (
	sectionGo    = "Go modules and toolchain"
	sectionUI    = "Web UI (JavaScript and CSS)"
	sectionOther = "Code built into Go modules"
)

// textFile is one license or notice file of a component.
type textFile struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// component is one piece of third-party software in an artifact.
type component struct {
	section string
	name    string
	version string
	license string
	note    string
	files   []textFile
}

// options selects what the notices file describes.
type options struct {
	dir       string
	platforms string
	tags      string
	cgo       bool
	ui        string
	apk       string
	pkg       string
}

func main() {
	var o options
	var out string
	var refresh bool
	flag.StringVar(&o.dir, "dir", ".", "directory of the Go module that is built")
	flag.StringVar(&o.platforms, "platforms", "linux/amd64", "comma separated GOOS/GOARCH list; the file covers all of them")
	flag.StringVar(&o.tags, "tags", "", "build tags of the build")
	flag.BoolVar(&o.cgo, "cgo", false, "the build uses cgo")
	flag.StringVar(&o.ui, "ui", "", "UI directory, when the program embeds the web UI")
	flag.StringVar(&o.apk, "apk", "", "apk database of an Alpine base image, to list its packages")
	flag.StringVar(&out, "o", "THIRD_PARTY_NOTICES", "output file")
	flag.BoolVar(&refresh, "refresh-swagger", false, "recreate extra/swagger-ui.json from the network and exit")
	flag.Parse()

	ctx := context.Background()
	if refresh {
		if err := refreshSwagger(ctx, o.ui, swaggerFile); err != nil {
			slog.LogAttrs(ctx, slog.LevelError, "refresh swagger-ui texts", slog.String("error", err.Error()))
			os.Exit(1)
		}
		return
	}
	if flag.NArg() != 1 {
		slog.LogAttrs(ctx, slog.LevelError, "exactly one main package is required")
		os.Exit(2)
	}
	o.pkg = flag.Arg(0)
	if err := run(ctx, o, out); err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "generate third-party notices", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

// run collects the components of the build and writes the notices file.
func run(ctx context.Context, o options, out string) error {
	components, err := goComponents(ctx, o)
	if err != nil {
		return err
	}
	if o.ui != "" {
		ui, err := uiComponents(o.ui)
		if err != nil {
			return err
		}
		components = append(components, ui...)
	}
	var packages []apkPackage
	var texts []baseText
	if o.apk != "" {
		if packages, err = readAPK(o.apk); err != nil {
			return err
		}
		if texts, err = baseImageTexts(extra, packages); err != nil {
			return err
		}
	}
	if err := os.WriteFile(out, []byte(render(components, packages, texts)), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", out, err)
	}
	slog.LogAttrs(ctx, slog.LevelInfo, "wrote third-party notices",
		slog.String("file", out),
		slog.Int("components", len(components)),
		slog.String("licenses", summary(components)),
		slog.Int("base_image_packages", len(packages)))
	return nil
}

// summary counts the components per section and license.
func summary(components []component) string {
	counts := map[string]int{}
	for _, c := range components {
		counts[c.section+" / "+c.license]++
	}
	parts := make([]string, 0, len(counts))
	for key, n := range counts {
		parts = append(parts, fmt.Sprintf("%s: %d", key, n))
	}
	slices.Sort(parts)
	return strings.Join(parts, "; ")
}
