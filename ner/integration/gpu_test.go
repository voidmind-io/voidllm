//go:build cgo && ORT

package integration

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	nermodel "github.com/voidmind-io/voidllm/ner/internal/model"
	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

// cpuShapeOps are the operators of the model that ONNX Runtime keeps on the
// CPU with the CUDA provider: they compute shapes, indices and single numbers,
// where the CPU is faster than moving them to the card and back. Any other
// operator on the CPU, or one of these with more than shapeBytes of output,
// means that the model does not really run on the GPU.
var cpuShapeOps = []string{
	"Cast", "Concat", "Div", "Equal", "Gather", "Mul", "ReduceProd", "Reshape",
	"Shape", "Slice", "Sqrt", "Squeeze", "Unsqueeze", "Where",
}

// shapeBytes is the largest output of an operator on a shape or a number.
const shapeBytes = 64

// gpuScoreDelta is how much a score on the GPU may differ from the CPU.
const gpuScoreDelta = 0.02

// TestGPUMatchesCPU opens the GLiNER model the way the helper does, on the CPU
// and on the GPU, expects the same spans and proves from a profile of the
// request, without the warm-up, that the MatMul and LSTM operators ran on the
// GPU and nothing but shape operators ran on the CPU. It needs NER_GPU=1,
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

	// detect opens the model, sends the texts when asked to and closes it.
	detect := func(device nermodel.Device, profilePrefix string, send bool) []spans.Span {
		t.Helper()
		loaded, err := nermodel.Open(context.Background(), nermodel.Config{
			Dir: dir, ONNX: "onnx/model.onnx", Name: "gliner", Kind: nermodel.KindGLiNER,
			ORTDir: ortDir, Workers: 1, Threads: 4, GLiNERThreshold: 0.05,
			Device: device, ProfilePrefix: profilePrefix,
		})
		if err != nil {
			t.Fatalf("open on %s: %v", device, err)
		}
		var found []spans.Span
		if send {
			found, err = loaded.Detector.Detect(context.Background(), texts, want, 0.5)
		}
		if cerr := loaded.Detector.Close(); cerr != nil {
			t.Errorf("close on %s: %v", device, cerr)
		}
		if err != nil {
			t.Fatalf("detect on %s: %v", device, err)
		}
		return found
	}
	warmUpOnly := filepath.Join(t.TempDir(), "warmup")
	profile := filepath.Join(t.TempDir(), "profile")
	onCPU := detect(nermodel.DeviceCPU, "", true)
	// A profile of the warm-up alone says how many runs to leave out.
	detect(nermodel.DeviceCUDA, warmUpOnly, false)
	onGPU := detect(nermodel.DeviceCUDA, profile, true)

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

	_, warmUpRuns := profiledNodes(t, warmUpOnly, 0)
	if warmUpRuns == 0 {
		t.Fatal("the warm-up ran no inference")
	}
	nodes, runs := profiledNodes(t, profile, warmUpRuns)
	if runs <= warmUpRuns {
		t.Fatalf("%d runs, %d of them warm-up: the request is not in the profile", runs, warmUpRuns)
	}
	var onCPUOps []string
	largest := 0
	for op, providers := range nodes {
		for provider := range providers {
			if provider == "CUDAExecutionProvider" {
				continue
			}
			onCPUOps = append(onCPUOps, op)
			seen := providers[provider]
			largest = max(largest, seen.maxOutput)
			if provider != "CPUExecutionProvider" || !slices.Contains(cpuShapeOps, op) || seen.maxOutput > shapeBytes {
				t.Errorf("%d %s runs on %s with up to %d bytes of output", seen.count, op, provider, seen.maxOutput)
			}
		}
	}
	slices.Sort(onCPUOps)
	t.Logf("%d warm-up runs, %d request runs, operators on the CPU: %v, largest output %d bytes", warmUpRuns, runs-warmUpRuns, onCPUOps, largest)
	for _, op := range []string{"MatMul", "LSTM"} {
		if nodes[op]["CUDAExecutionProvider"].count == 0 {
			t.Errorf("no %s ran on the GPU: %v", op, nodes[op])
		}
	}
	t.Logf("operator runs by provider: MatMul %v, Gemm %v, LSTM %v", nodes["MatMul"], nodes["Gemm"], nodes["LSTM"])
}

// opRuns is what a profile says about one operator on one provider.
type opRuns struct {
	count, maxOutput int
}

// profiledNodes reads the profile written with prefix. It counts the model
// runs in it and, after the first skip of them, the operator runs by operator
// and execution provider. The events of a run precede its model_run event.
func profiledNodes(t *testing.T, prefix string, skip int) (map[string]map[string]opRuns, int) {
	t.Helper()
	files, err := filepath.Glob(prefix + "*.json")
	if err != nil || len(files) != 1 {
		t.Fatalf("profiles written: %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var events []struct {
		Category string `json:"cat"`
		Name     string `json:"name"`
		Args     struct {
			Op       string `json:"op_name"`
			Provider string `json:"provider"`
			Output   string `json:"output_size"`
		} `json:"args"`
	}
	if err := json.Unmarshal(data, &events); err != nil {
		t.Fatal(err)
	}
	nodes, runs := map[string]map[string]opRuns{}, 0
	for _, e := range events {
		switch {
		case e.Category == "Session" && e.Name == "model_run":
			runs++
		case e.Category == "Node" && e.Args.Provider != "" && runs >= skip:
			if nodes[e.Args.Op] == nil {
				nodes[e.Args.Op] = map[string]opRuns{}
			}
			size, err := strconv.Atoi(e.Args.Output)
			if err != nil {
				t.Fatalf("output size of %s: %v", e.Name, err)
			}
			seen := nodes[e.Args.Op][e.Args.Provider]
			nodes[e.Args.Op][e.Args.Provider] = opRuns{seen.count + 1, max(seen.maxOutput, size)}
		}
	}
	return nodes, runs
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
