package model

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

func TestScanQuantized(t *testing.T) {
	t.Parallel()
	node := func(op string) string { return "\x0a\x01x" + "\x22" + string(rune(len(op))) + op + "\x3a\x00" }
	pad := strings.Repeat("\x00weights", 40)
	for name, c := range map[string]struct {
		data string
		want bool
	}{
		"dynamic quantize linear": {pad + node("DynamicQuantizeLinear") + pad, true},
		"integer matmul":          {pad + node("MatMulInteger"), true},
		"quantized lstm":          {node("DynamicQuantizeLSTM") + pad, true},
		"static matmul":           {pad + node("QLinearMatMul"), true},
		"integer convolution":     {node("ConvInteger") + pad, true},
		"float model":             {pad + node("MatMul") + node("LSTM") + pad, false},
		// These have CUDA kernels.
		"quantize and dequantize": {node("QuantizeLinear") + node("DequantizeLinear"), false},
		// Only the operator type counts, not a node that is named after one.
		"node name only": {"\x1a\x0dMatMulInteger" + pad, false},
		"empty":          {"", false},
	} {
		// Every read size puts the boundary somewhere else, also inside an
		// operator name.
		for size := 1; size <= 40; size++ {
			got, err := scanQuantized(strings.NewReader(c.data), size)
			if err != nil || got != c.want {
				t.Fatalf("%s, reads of %d: %v, %v, want %v", name, size, got, err, c.want)
			}
		}
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("broken disk") }

func TestQuantizedErrors(t *testing.T) {
	t.Parallel()
	if _, err := scanQuantized(failingReader{}, 8); err == nil {
		t.Error("a read error was lost")
	}
	if _, err := Quantized(filepath.Join(t.TempDir(), "missing.onnx")); err == nil {
		t.Error("a missing file was accepted")
	}
}

func TestValidateDevice(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		device Device
		id     int
		idSet  bool
		ok     bool
	}{
		"empty":             {"", 0, false, true},
		"cpu":               {DeviceCPU, 0, false, true},
		"cpu with gpu id":   {DeviceCPU, 0, true, false},
		"empty with gpu id": {"", 1, true, false},
		"cuda":              {DeviceCUDA, 1, true, true},
		"negative id":       {DeviceCUDA, -1, true, false},
		"unknown":           {"gpu", 0, false, false},
	} {
		if err := ValidateDevice(c.device, c.id, c.idSet); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	for cpus, want := range map[int]int{0: 1, 1: 1, 4: 4, 24: 4} {
		if got := GPUThreads(cpus); got != want {
			t.Errorf("GPUThreads(%d) = %d, want %d", cpus, got, want)
		}
	}
	if Device("").Name() != "cpu" || DeviceCUDA.Name() != "cuda" {
		t.Error("device names")
	}
}

// onnxDir returns a model directory whose ONNX file has the given content.
func onnxDir(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "model.onnx"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// gpuRunner records what reaches the runtime.
type gpuRunner struct {
	err     error
	windows [][]string
	texts   [][]string
	prompts []string
}

func (r *gpuRunner) Cost(string) int { return 1 }

func (r *gpuRunner) Classify(_ context.Context, windows []string) ([][]spans.Token, error) {
	r.windows = append(r.windows, windows)
	return make([][]spans.Token, len(windows)), r.err
}

func (r *gpuRunner) Extract(_ context.Context, texts, prompts []string) ([][]glinerEntity, error) {
	r.texts, r.prompts = append(r.texts, texts), prompts
	return make([][]glinerEntity, len(texts)), r.err
}

func TestOpenOnGPU(t *testing.T) {
	t.Parallel()
	quantized := "\x22\x0dMatMulInteger"
	for _, kind := range []Kind{KindTokCls, KindGLiNER} {
		for name, c := range map[string]struct {
			content string
			device  Device
			fail    error
			// runs is how often each worker must have run before Open returned.
			runs    int
			wantErr string
		}{
			"gpu warms up every worker":  {device: DeviceCUDA, runs: 1},
			"cpu has no warm-up":         {device: DeviceCPU},
			"cpu takes quantized models": {content: quantized, device: DeviceCPU},
			"gpu refuses quantized":      {content: quantized, device: DeviceCUDA, wantErr: modelstore.GPUModelID},
			"warm-up failure":            {device: DeviceCUDA, fail: errors.New("out of memory"), runs: 1, wantErr: "gpu warm-up: out of memory"},
			"unknown device":             {device: "tpu", wantErr: "unknown device"},
		} {
			t.Run(string(kind)+" "+name, func(t *testing.T) {
				t.Parallel()
				runners := []*gpuRunner{{err: c.fail}, {err: c.fail}}
				var devices []Device
				closed := false
				start := func(_ context.Context, cfg Config, _ string) (*backend, error) {
					devices = append(devices, cfg.Device)
					be := &backend{close: func() error { closed = true; return nil }}
					for _, r := range runners {
						if cfg.Kind == KindTokCls {
							be.tok = append(be.tok, r)
						} else {
							be.gliner = append(be.gliner, r)
						}
					}
					return be, nil
				}
				loaded, err := openWith(context.Background(), Config{Dir: onnxDir(t, c.content), Kind: kind,
					Workers: 2, Threads: 1, ChunkTokens: 400, OverlapTokens: 64, Device: c.device}, start)
				if c.wantErr == "" && (err != nil || loaded == nil) {
					t.Fatalf("open: %v", err)
				}
				if c.wantErr != "" {
					if err == nil || loaded != nil || !strings.Contains(err.Error(), c.wantErr) {
						t.Fatalf("open = %v, %v, want an error with %q", loaded, err, c.wantErr)
					}
				}
				// The runtime is started once, for the device asked for: there
				// is no second attempt on another one.
				if len(devices) > 1 || (len(devices) == 1 && devices[0] != c.device) {
					t.Errorf("runtime started for %v", devices)
				}
				if c.fail != nil && !closed {
					t.Error("the backend stayed open")
				}
				for i, r := range runners {
					// A failed warm-up stops at the first worker.
					want := c.runs
					if c.fail != nil && i > 0 {
						want = 0
					}
					if got := len(r.windows) + len(r.texts); got != want {
						t.Errorf("worker %d ran %d times, want %d", i, got, want)
					}
					if want == 0 {
						continue
					}
					if kind == KindTokCls {
						if len(r.windows[0]) != tokBatch {
							t.Errorf("warm-up ran %d windows, want a full batch of %d", len(r.windows[0]), tokBatch)
						}
					} else if words := len(strings.Fields(r.texts[0][0])); words < 8*384 || !slices.Contains(r.prompts, "person") {
						t.Errorf("warm-up ran %d words with prompts %v", words, r.prompts)
					}
				}
			})
		}
	}
}

func TestCatalogQuantizedMatchesGPUModel(t *testing.T) {
	t.Parallel()
	m, err := modelstore.LookupModel(modelstore.GPUModelID)
	if err != nil || m.Quantized || !m.Published() {
		t.Fatalf("the model named for the GPU: %+v, %v", m, err)
	}
}
