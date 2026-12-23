package ci

import (
	"os"
	"regexp"
	"testing"
)

// TestGPUImageRuntimeVersion keeps the ONNX Runtime of the self-built GPU
// image at the version of the images it builds on: the helper in them speaks
// the API of that version.
func TestGPUImageRuntimeVersion(t *testing.T) {
	re := regexp.MustCompile(`(?m)^ARG ORT_VERSION=(\S+)$`)
	version := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		m := re.FindSubmatch(data)
		if m == nil {
			t.Fatalf("%s sets no ORT_VERSION", path)
		}
		return string(m[1])
	}
	cpu := version("../../Dockerfile.ner")
	gpu := version("../../examples/ner-service/Dockerfile.gpu")
	if cpu != gpu {
		t.Errorf("Dockerfile.ner has ONNX Runtime %s, Dockerfile.gpu %s", cpu, gpu)
	}
}
