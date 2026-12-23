//go:build unix

package ner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// scriptHelper writes a shell script that stands in for the helper: it records
// its arguments and environment and then runs body.
func scriptHelper(t *testing.T, body string) (bin, dir string) {
	t.Helper()
	dir = shortDir(t)
	bin = filepath.Join(dir, "helper.sh")
	script := "#!/bin/sh\nPATH=/usr/bin:/bin\necho \"$@\" > " + dir + "/args\nenv > " + dir + "/env\n" + body + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, dir
}

func recorded(t *testing.T, dir, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func deviceSupervisor(bin, device string, gpuID int) *Supervisor {
	return NewSupervisor(SupervisorOptions{Binary: bin, ModelDir: "/m", ModelKind: "gliner", ORTDir: "/ort",
		Device: device, GPUID: gpuID, StartTimeout: 3 * time.Second, StopGrace: time.Second}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestSupervisor_DeviceArgsAndEnvironment(t *testing.T) {
	t.Setenv("LD_LIBRARY_PATH", "/opt/cuda/lib")
	t.Setenv("CUDA_VISIBLE_DEVICES", "")
	t.Setenv("VOIDLLM_DEVICE_TEST_SECRET", "not for the helper")

	for _, device := range []string{"", "cpu"} {
		s := deviceSupervisor("x", device, 0)
		if args := s.helperArgs("/s", "/t"); slices.Contains(args, "-device") || slices.Contains(args, "-gpu-id") {
			t.Errorf("device %q changes the arguments: %v", device, args)
		}
		if env := s.helperEnv(); len(env) != 1 || !strings.HasPrefix(env[0], "PATH=") {
			t.Errorf("device %q changes the environment: %v", device, env)
		}
	}

	s := deviceSupervisor("x", "cuda", 2)
	args := strings.Join(s.helperArgs("/s", "/t"), " ")
	if !strings.HasSuffix(args, "-device cuda -gpu-id 2") {
		t.Errorf("args = %s", args)
	}
	env := s.helperEnv()
	for _, want := range []string{"LD_LIBRARY_PATH=/opt/cuda/lib", "CUDA_VISIBLE_DEVICES="} {
		if !slices.Contains(env, want) {
			t.Errorf("environment misses %q: %v", want, env)
		}
	}
	if len(env) != 3 {
		t.Errorf("environment = %v", env)
	}

	for _, name := range []string{"LD_LIBRARY_PATH", "CUDA_VISIBLE_DEVICES"} {
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	if env := s.helperEnv(); len(env) != 1 {
		t.Errorf("unset variables are passed on: %v", env)
	}
}

func TestSupervisor_CheckDevice(t *testing.T) {
	t.Setenv("LD_LIBRARY_PATH", "/opt/cuda/lib")

	bin, dir := scriptHelper(t, "exit 0")
	if err := deviceSupervisor(bin, "cuda", 1).CheckDevice(context.Background()); err != nil {
		t.Fatalf("check: %v", err)
	}
	if got := recorded(t, dir, "args")[0]; got != "-check-runtime -device cuda -gpu-id 1 -ort-dir /ort" {
		t.Errorf("args = %q", got)
	}
	if !slices.Contains(recorded(t, dir, "env"), "LD_LIBRARY_PATH=/opt/cuda/lib") {
		t.Error("the check runs without LD_LIBRARY_PATH")
	}

	bin, dir = scriptHelper(t, `echo '{"msg":"voidllm-ner failed","error":"start onnx runtime with cuda: no card"}' >&2; exit 1`)
	err := deviceSupervisor(bin, "cuda", 0).CheckDevice(context.Background())
	if !errors.Is(err, ErrDeviceUnavailable) || !strings.Contains(err.Error(), "gpu_unavailable") || strings.Contains(err.Error(), "no card") {
		t.Errorf("check = %v", err)
	}
	if resolveReason(err) != "gpu_unavailable" {
		t.Errorf("reason = %q", resolveReason(err))
	}

	// The CPU needs no check, so no process is started.
	if err := deviceSupervisor(filepath.Join(dir, "missing"), "cpu", 0).CheckDevice(context.Background()); err != nil {
		t.Errorf("check on the CPU: %v", err)
	}
	if err := deviceSupervisor(filepath.Join(dir, "missing"), "cuda", 0).CheckDevice(context.Background()); err == nil {
		t.Error("a missing binary passed the check")
	}

	bin, _ = scriptHelper(t, "exec sleep 30")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := deviceSupervisor(bin, "cuda", 0).CheckDevice(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("canceled check = %v", err)
	}
}

func TestSupervisor_StartOnUnusableGPU(t *testing.T) {
	for name, c := range map[string]struct {
		message, want string
		device        bool
	}{
		"no gpu":    {"open model: start onnx runtime with cuda: x", "gpu_unavailable", true},
		"quantized": {"open model: quantized model cannot run on a gpu: x", "gliner-multi-pii-v1", false},
		"warm-up":   {"open model: gpu warm-up: x", "gpu_warmup_failed", false},
	} {
		bin, _ := scriptHelper(t, `echo '{"msg":"voidllm-ner failed","error":"`+c.message+`"}' >&2; exit 1`)
		s := deviceSupervisor(bin, "cuda", 0)
		s.opts.SocketDir = filepath.Join(shortDir(t), "s")
		err := s.Start(context.Background())
		if err == nil || !strings.Contains(err.Error(), c.want) || errors.Is(err, ErrDeviceUnavailable) != c.device {
			t.Errorf("%s: start = %v", name, err)
		}
		stopSupervisor(t, s)
	}
}

func TestClientIgnoresDeviceInReadyz(t *testing.T) {
	sock := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.WriteString(w, `{"status":"ready","model":"m","sha256":"ab","labels":["PERSON"],"device":"cuda"}`); err != nil {
			t.Error(err)
		}
	})}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	c := newClient(sock, "t", []string{"PERSON"}, 0.5)
	defer c.close()
	info, err := c.ready(context.Background())
	if err != nil || info.sha != "ab" {
		t.Errorf("ready = %+v, %v", info, err)
	}
}
