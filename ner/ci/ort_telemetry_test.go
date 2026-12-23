package ci

import (
	"os"
	"regexp"
	"testing"
)

// reviewedORTVersion is the ONNX Runtime release whose network behaviour was
// checked. The library ships with telemetry switched on, and the switch that
// turns it off (ORT_DISABLE_TELEMETRY) and its timing belong to the release.
// Before changing this value for a new release, read
// onnxruntime/core/platform/telemetry_1ds.cc and telemetry_environment.h of
// that tag, trace a helper without the switch and with it, and adjust
// telemetryWindow of the no-egress tests.
const reviewedORTVersion = "1.32.0"

// TestORTVersionReviewed fails when a build or CI uses an ONNX Runtime release
// nobody has looked at, and when an image drops the telemetry switch.
func TestORTVersionReviewed(t *testing.T) {
	read := func(path string) []byte {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	images := []string{"../../Dockerfile.ner", "../../examples/ner-service/Dockerfile.gpu"}
	version := regexp.MustCompile(`(?m)(?:^ARG ORT_VERSION=|^\s+ORT_VERSION: ")([0-9][^"\s]*)`)
	for _, path := range append([]string{"../../.github/workflows/ci.yml"}, images...) {
		found := version.FindAllSubmatch(read(path), -1)
		if len(found) == 0 {
			t.Errorf("%s sets no ORT_VERSION", path)
		}
		for _, m := range found {
			if string(m[1]) != reviewedORTVersion {
				t.Errorf("%s uses ONNX Runtime %s, reviewed is %s (see reviewedORTVersion)", path, m[1], reviewedORTVersion)
			}
		}
	}
	setting := regexp.MustCompile(`(?m)^(?:ENV\s+|\s+)ORT_DISABLE_TELEMETRY=1(?:[ \t\\]|$)`)
	// Dockerfile.ner has two final images, the helper and VoidLLM with it.
	for path, want := range map[string]int{images[0]: 2, images[1]: 1} {
		if got := len(setting.FindAll(read(path), -1)); got != want {
			t.Errorf("%s sets ORT_DISABLE_TELEMETRY=1 %d times, want %d", path, got, want)
		}
	}
	// The GPU build runs the helper with network access.
	gpu := read(images[1])
	env := setting.FindIndex(gpu)
	check := regexp.MustCompile(`(?m)^RUN .*"-check-runtime"`).FindIndex(gpu)
	if check == nil {
		t.Errorf("%s has no -check-runtime step", images[1])
	} else if env == nil || env[0] > check[0] {
		t.Errorf("%s sets ORT_DISABLE_TELEMETRY=1 only after its -check-runtime step", images[1])
	}
}
