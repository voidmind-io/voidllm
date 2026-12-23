package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/ner/internal/model"
)

func TestDeviceFlags(t *testing.T) {
	t.Parallel()
	base := []string{"-socket", "/s", "-model-dir", "/m"}
	threads := model.GPUThreads(runtime.NumCPU())
	defWorkers, defThreads := model.DefaultParallelism(runtime.NumCPU())
	for name, c := range map[string]struct {
		args                               []string
		device                             model.Device
		gpuID, workers, threads, inflights int
	}{
		"cpu":            {nil, model.DeviceCPU, 0, defWorkers, defThreads, 4 * defWorkers},
		"cuda":           {[]string{"-device", "cuda", "-gpu-id", "2"}, model.DeviceCUDA, 2, 1, threads, 16},
		"cuda, all set":  {[]string{"-device", "cuda", "-workers", "3", "-threads", "9", "-max-inflight", "5"}, model.DeviceCUDA, 0, 3, 9, 5},
		"cuda, workers":  {[]string{"-workers", "2", "-device", "cuda"}, model.DeviceCUDA, 0, 2, threads, 16},
		"cuda, inflight": {[]string{"-device", "cuda", "-max-inflight", "0"}, model.DeviceCUDA, 0, 1, threads, 16},
	} {
		o, err := parseFlags(append(slices.Clone(base), c.args...))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if o.cfg.Device != c.device || o.cfg.GPUID != c.gpuID || o.cfg.Workers != c.workers || o.cfg.Threads != c.threads || o.maxInflight != c.inflights {
			t.Errorf("%s: device %s %d, %d workers, %d threads, %d inflight", name, o.cfg.Device, o.cfg.GPUID, o.cfg.Workers, o.cfg.Threads, o.maxInflight)
		}
	}
	for name, args := range map[string][]string{
		"gpu id alone":    {"-gpu-id", "0"},
		"gpu id with cpu": {"-device", "cpu", "-gpu-id", "1"},
		"negative gpu id": {"-device", "cuda", "-gpu-id", "-1"},
		"unknown device":  {"-device", "rocm"},
	} {
		if _, err := parseFlags(append(slices.Clone(base), args...)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	o, err := parseFlags([]string{"-check-runtime", "-device", "cuda", "-gpu-id", "1"})
	if err != nil || !o.checkRuntime || o.cfg.Device != model.DeviceCUDA || o.cfg.GPUID != 1 {
		t.Errorf("check-runtime: %+v, %v", o.cfg, err)
	}
}

func TestServeDeviceFromEnvironment(t *testing.T) {
	t.Parallel()
	env := map[string]string{"VOIDLLM_NER_DEVICE": "cuda", "VOIDLLM_NER_GPU_ID": "1", "VOIDLLM_NER_THREADS": "7"}
	o, err := parseServeFlags([]string{"-listen", "127.0.0.1:0"}, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if o.cfg.Device != model.DeviceCUDA || o.cfg.GPUID != 1 || o.cfg.Workers != 1 || o.cfg.Threads != 7 || o.maxInflight != 16 {
		t.Errorf("device %s %d, %d workers, %d threads, %d inflight", o.cfg.Device, o.cfg.GPUID, o.cfg.Workers, o.cfg.Threads, o.maxInflight)
	}
	delete(env, "VOIDLLM_NER_DEVICE")
	if _, err := parseServeFlags([]string{"-listen", "127.0.0.1:0"}, func(k string) string { return env[k] }); err == nil {
		t.Error("VOIDLLM_NER_GPU_ID without cuda was accepted")
	}
}

func TestServeRefusesQuantizedCatalogModelOnGPU(t *testing.T) {
	f := newFixture(t)
	f.args = append(f.args, "-listen", "127.0.0.1:0", "-device", "cuda")
	err := serve(context.Background(), f.args, f.deps, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if !errors.Is(err, model.ErrQuantized) || !strings.Contains(err.Error(), modelstore.GPUModelID) {
		t.Fatalf("serve = %v", err)
	}
}

func TestLoadModelChecksTheGPUBeforeTheDownload(t *testing.T) {
	t.Parallel()
	catalog, err := modelstore.LookupModel(modelstore.GPUModelID)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, fail := range map[string]error{"unusable": errors.New("no card"), "usable": nil} {
		var steps []string
		deps := serveDeps{
			check: func(_ context.Context, _ string, d model.Device, id int) error {
				steps = append(steps, "check "+d.Name())
				return fail
			},
			resolve: func(context.Context, modelstore.Model, modelstore.FetchOptions) (modelstore.ResolvedModel, error) {
				steps = append(steps, "resolve")
				return modelstore.ResolvedModel{}, nil
			},
			open: func(context.Context, model.Config) (*model.Loaded, error) {
				steps = append(steps, "open")
				return &model.Loaded{}, nil
			},
		}
		o := serveOptions{dataDir: t.TempDir(), cfg: model.Config{Device: model.DeviceCUDA}}
		_, err := loadModel(context.Background(), o, catalog, deps, log)
		want := []string{"check cuda", "resolve", "open"}
		if fail != nil {
			want = want[:1]
		}
		if !errors.Is(err, fail) || !slices.Equal(steps, want) {
			t.Errorf("%s: %v after %v", name, err, steps)
		}
		// A local model has nothing to download; opening it checks the GPU.
		steps = nil
		o.modelDir = t.TempDir()
		if _, err := loadModel(context.Background(), o, catalog, deps, log); err != nil || !slices.Equal(steps, []string{"open"}) {
			t.Errorf("%s, local model: %v after %v", name, err, steps)
		}
	}
}

// TestReadyzNamesTheDevice runs serve mode with a stand-in model.
func TestReadyzNamesTheDevice(t *testing.T) {
	f := newFixture(t)
	f.env[licenseEnv] = licenseKey(t, license.FeatureSSOOIDC)
	f.args = append(f.args, "-listen", "127.0.0.1:0", "-model-dir", t.TempDir(), "-device", "cuda")
	close(f.release)
	r := f.start()
	c := &http.Client{Timeout: wait}
	deadline := time.After(wait)
	for {
		code, body := call(t, c, http.MethodGet, "http://"+r.addr.String()+"/readyz", "")
		if code == http.StatusOK {
			if !strings.Contains(body, `"device":"cuda"`) {
				t.Errorf("readyz = %s", body)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatalf("not ready: %d %s", code, body)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if cfg := <-f.opened; cfg.Device != model.DeviceCUDA || cfg.Workers != 1 {
		t.Errorf("opened with %s, %d workers", cfg.Device, cfg.Workers)
	}
}

func TestHelperUmask(t *testing.T) {
	t.Parallel()
	// The CUDA kernel cache needs directories the helper can enter; nothing
	// may be readable by others, and the CPU stays as it was.
	for device, want := range map[model.Device]int{model.DeviceCPU: 0o177, "": 0o177, model.DeviceCUDA: 0o077} {
		if got := helperUmask(device); got != want {
			t.Errorf("umask of %q = %o, want %o", device, got, want)
		}
	}
}

// TestCheckRuntimeWorkDir checks that -check-runtime looks for a relative
// -ort-dir where a normal start would: in -workdir. Not parallel, the working
// directory belongs to the process.
func TestCheckRuntimeWorkDir(t *testing.T) {
	t.Chdir(t.TempDir())
	workdir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	err = run([]string{"-check-runtime", "-workdir", workdir, "-ort-dir", "missing"}, io.Discard, slog.New(slog.DiscardHandler))
	if err == nil {
		t.Fatal("no runtime there, yet the check succeeded")
	}
	if got, err := os.Getwd(); err != nil || got != workdir {
		t.Errorf("the check ran in %q (%v), want %q", got, err, workdir)
	}
}
