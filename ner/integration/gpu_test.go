//go:build cgo && ORT

package integration

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	nermodel "github.com/voidmind-io/voidllm/ner/internal/model"
	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

// gpuScoreDelta is how much a score on the GPU may differ from the CPU.
const gpuScoreDelta = 0.02

// TestGPUMatchesCPU opens the GLiNER model the way the helper does, on the CPU
// and on the GPU, expects the same spans and proves from a profile of the GPU
// run that the MatMul and LSTM operators ran on the GPU. It needs NER_GPU=1,
// the CUDA build of ONNX Runtime in NER_ORT_DIR, its libraries on
// LD_LIBRARY_PATH and the FP32 model in NER_GLINER_DIR.
func TestGPUMatchesCPU(t *testing.T) {
	if os.Getenv("NER_GPU") != "1" {
		t.Skip("NER_GPU is not set")
	}
	ortDir, dir := os.Getenv("NER_ORT_DIR"), os.Getenv("NER_GLINER_DIR")
	if ortDir == "" || dir == "" {
		t.Fatal("NER_ORT_DIR and NER_GLINER_DIR are required with NER_GPU=1")
	}
	long := strings.Repeat("The quarterly figures were discussed at length in the meeting room. ", 120) +
		"Afterwards Nadia Invented of Placeholder Industries Ltd drove to 7 Sample Lane in Exampleton."
	texts := []string{
		"Sehr geehrte Frau Beispielmann aus München, ich bin Anna Erfunden von der Muster GmbH.",
		"John Placeholder moved from Boston to 12 Invented Street in Berlin last year.",
		"",
		long,
	}
	want := []string{"PERSON", "ORG", "LOCATION", "ADDRESS"}

	profile := filepath.Join(t.TempDir(), "profile")
	detect := func(device nermodel.Device, profilePrefix string) []spans.Span {
		t.Helper()
		loaded, err := nermodel.Open(context.Background(), nermodel.Config{
			Dir: dir, ONNX: "onnx/model.onnx", Name: "gliner", Kind: nermodel.KindGLiNER,
			ORTDir: ortDir, Workers: 1, Threads: 4, GLiNERThreshold: 0.05,
			Device: device, ProfilePrefix: profilePrefix,
		})
		if err != nil {
			t.Fatalf("open on %s: %v", device, err)
		}
		found, err := loaded.Detector.Detect(context.Background(), texts, want, 0.5)
		if cerr := loaded.Detector.Close(); cerr != nil {
			t.Errorf("close on %s: %v", device, cerr)
		}
		if err != nil {
			t.Fatalf("detect on %s: %v", device, err)
		}
		return found
	}
	onCPU := detect(nermodel.DeviceCPU, "")
	onGPU := detect(nermodel.DeviceCUDA, profile)

	if len(onCPU) < 6 {
		t.Fatalf("only %d spans on the CPU, the comparison would prove little", len(onCPU))
	}
	if len(onCPU) != len(onGPU) {
		t.Fatalf("CPU found %d spans, GPU %d:\n%+v\n%+v", len(onCPU), len(onGPU), onCPU, onGPU)
	}
	maxDelta := 0.0
	for i, c := range onCPU {
		g := onGPU[i]
		delta := math.Abs(c.Score - g.Score)
		maxDelta = max(maxDelta, delta)
		if c.Index != g.Index || c.Start != g.Start || c.End != g.End || c.Type != g.Type || delta > gpuScoreDelta {
			t.Errorf("span %d: CPU %+v, GPU %+v", i, c, g)
		}
	}
	t.Logf("%d equal spans, largest score difference %.4f", len(onCPU), maxDelta)

	nodes := profiledNodes(t, profile)
	for _, op := range []string{"MatMul", "LSTM"} {
		if nodes[op]["CUDAExecutionProvider"] == 0 {
			t.Errorf("no %s ran on the GPU: %v", op, nodes[op])
		}
		for provider, n := range nodes[op] {
			if provider != "CUDAExecutionProvider" {
				t.Errorf("%d %s runs on %s", n, op, provider)
			}
		}
	}
	t.Logf("operator runs by provider: MatMul %v, Gemm %v, LSTM %v", nodes["MatMul"], nodes["Gemm"], nodes["LSTM"])
}

// profiledNodes reads the profiles written with prefix and counts the operator
// runs by operator and execution provider.
func profiledNodes(t *testing.T, prefix string) map[string]map[string]int {
	t.Helper()
	files, err := filepath.Glob(prefix + "*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no profile written: %v", err)
	}
	nodes := map[string]map[string]int{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var events []struct {
			Category string `json:"cat"`
			Args     struct {
				Op       string `json:"op_name"`
				Provider string `json:"provider"`
			} `json:"args"`
		}
		if err := json.Unmarshal(data, &events); err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if e.Category != "Node" || e.Args.Provider == "" {
				continue
			}
			if nodes[e.Args.Op] == nil {
				nodes[e.Args.Op] = map[string]int{}
			}
			nodes[e.Args.Op][e.Args.Provider]++
		}
	}
	return nodes
}

// TestCUDAFailsOnCPURuntime is the guard against a silent fallback: with the
// CPU build of ONNX Runtime device cuda must fail, in the preflight and when a
// model is opened.
func TestCUDAFailsOnCPURuntime(t *testing.T) {
	ortDir := need(t, "NER_ORT_DIR")
	if _, err := os.Stat(filepath.Join(ortDir, "libonnxruntime_providers_cuda.so")); err == nil {
		t.Skip("NER_ORT_DIR holds the CUDA build of ONNX Runtime")
	}
	if err := nermodel.CheckRuntime(context.Background(), ortDir, nermodel.DeviceCPU, 0); err != nil {
		t.Fatalf("the runtime itself does not load: %v", err)
	}
	err := nermodel.CheckRuntime(context.Background(), ortDir, nermodel.DeviceCUDA, 0)
	if err == nil || !strings.Contains(err.Error(), "start onnx runtime with cuda") {
		t.Errorf("preflight = %v, want a cuda error", err)
	}
	// The runtime is refused before the model is read, so any file that is not
	// quantized serves.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "model.onnx"), []byte("not a model"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := nermodel.Open(context.Background(), nermodel.Config{
		Dir: dir, Kind: nermodel.KindGLiNER, ORTDir: ortDir, Workers: 1, Threads: 1, Device: nermodel.DeviceCUDA,
	})
	if err == nil {
		if cerr := loaded.Detector.Close(); cerr != nil {
			t.Error(cerr)
		}
		t.Fatal("a model opened with device cuda on the CPU build")
	}
	if !strings.Contains(err.Error(), "start onnx runtime with cuda") {
		t.Errorf("open = %v, want a cuda error", err)
	}
}
