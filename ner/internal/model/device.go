package model

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/ner/internal/labels"
	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

// Device is the processor the model runs on.
type Device string

// Supported devices. The empty value means DeviceCPU.
const (
	// DeviceCPU runs inference on the CPU.
	DeviceCPU Device = "cpu"
	// DeviceCUDA runs inference on an NVIDIA GPU. It needs the CUDA build of
	// ONNX Runtime, and there is never a fallback to the CPU.
	DeviceCUDA Device = "cuda"
)

// Defaults of a helper that runs on a GPU. More workers would not be faster
// and each would hold its own copy of the model in GPU memory.
const (
	// GPUWorkers is the default number of inference sessions on a GPU.
	GPUWorkers = 1
	// GPUInflight is the default number of detect requests admitted at once
	// on a GPU.
	GPUInflight = 16
	// gpuMaxThreads bounds the default number of intra-op threads on a GPU.
	gpuMaxThreads = 4
)

// ErrQuantized reports a quantized model on a GPU: it loads, but parts of it
// run on the CPU.
var ErrQuantized = errors.New("quantized model cannot run on a gpu")

// GPUThreads returns the default number of intra-op threads on a GPU.
func GPUThreads(cpus int) int { return min(gpuMaxThreads, max(1, cpus)) }

// ValidateDevice checks a device name and GPU number. gpuIDSet says whether
// the operator gave a GPU number, which only a GPU can use.
func ValidateDevice(device Device, gpuID int, gpuIDSet bool) error {
	switch device {
	case "", DeviceCPU:
		if gpuIDSet {
			return errors.New("gpu id needs device cuda")
		}
	case DeviceCUDA:
		if gpuID < 0 {
			return errors.New("gpu id must not be negative")
		}
	default:
		return fmt.Errorf("unknown device %q, use cpu or cuda", device)
	}
	return nil
}

// Name returns the device, DeviceCPU for the empty value.
func (d Device) Name() string {
	if d == "" {
		return string(DeviceCPU)
	}
	return string(d)
}

// checkGPUModel refuses a model that would not run completely on the GPU.
func checkGPUModel(onnxPath string) error {
	quantized, err := Quantized(onnxPath)
	if err != nil {
		return err
	}
	if quantized {
		return fmt.Errorf("%w: parts of it would run on the CPU; use an FP32 model such as %s", ErrQuantized, modelstore.GPUModelID)
	}
	return nil
}

// warmUpSentence is invented text for the first inference on a GPU.
const warmUpSentence = "Yesterday Maria Example of Sample Works GmbH met Tom Placeholder at 12 Invented Street in Faketown. "

// warmUpRepeats makes the warm-up text long enough to fill a whole batch of
// windows of either model kind.
const warmUpRepeats = 200

// warmUp runs one full batch on every worker before the model counts as
// loaded. The first inference on a GPU takes seconds, longer than the request
// deadline of VoidLLM, and it is where a GPU without enough memory fails.
func warmUp(ctx context.Context, be *backend, cfg Config) error {
	text := strings.Repeat(warmUpSentence, warmUpRepeats)
	for _, r := range be.tok {
		windows := spans.Plan(text, r.Cost, cfg.ChunkTokens, cfg.OverlapTokens)
		inputs := make([]string, 0, tokBatch)
		for _, w := range windows[:min(tokBatch, len(windows))] {
			inputs = append(inputs, text[w.Start:w.End])
		}
		if _, err := r.Classify(ctx, inputs); err != nil {
			return fmt.Errorf("gpu warm-up: %w", err)
		}
	}
	var prompts []string
	for _, l := range labels.PromptLabels() {
		p, ok := labels.Prompt(l)
		if !ok {
			return fmt.Errorf("gpu warm-up: label %q has no prompt", l)
		}
		prompts = append(prompts, p)
	}
	for _, r := range be.gliner {
		if _, err := r.Extract(ctx, []string{text}, prompts); err != nil {
			return fmt.Errorf("gpu warm-up: %w", err)
		}
	}
	return nil
}
