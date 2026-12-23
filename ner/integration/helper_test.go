//go:build cgo && ORT

// Package integration runs the real voidllm-ner binary against real ONNX
// models. It needs the ONNX Runtime library and a model directory, given by
// environment variables; without them the tests are skipped, unless
// NER_REQUIRE=1 turns a missing prerequisite into a failure (used in CI).
package integration

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

const token = "integration-test-token-0123456789"

var binary string

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "voidllm-ner-it-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "tempdir:", err)
		return 1
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintln(os.Stderr, "cleanup:", err)
		}
	}()
	binary = filepath.Join(dir, "voidllm-ner")
	build := exec.Command("go", "build", "-tags", "ORT", "-trimpath", "-o", binary, "../cmd/voidllm-ner")
	build.Env = append(os.Environ(), "CGO_ENABLED=1")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build helper: %v\n%s", err, out)
		return 1
	}
	return m.Run()
}

// need returns the value of an environment variable or skips (fails with
// NER_REQUIRE=1) the test.
func need(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		if os.Getenv("NER_REQUIRE") == "1" {
			t.Fatalf("%s is required", name)
		}
		t.Skipf("%s is not set", name)
	}
	return v
}

type model struct {
	dir, onnx, kind string
}

func distil(t *testing.T) model {
	t.Helper()
	onnx := os.Getenv("NER_DISTIL_ONNX")
	if onnx == "" {
		onnx = "model_quantized.onnx"
	}
	return model{dir: need(t, "NER_DISTIL_DIR"), onnx: onnx, kind: "tokcls"}
}

// gliner returns the GLiNER model, or skips the test. GLiNER is optional even
// with NER_REQUIRE=1: the model is over a gigabyte, so CI does not download it
// and these tests run only where NER_GLINER_DIR is set (locally).
func gliner(t *testing.T) model {
	t.Helper()
	onnx := os.Getenv("NER_GLINER_ONNX")
	if onnx == "" {
		onnx = "model.onnx"
	}
	dir := os.Getenv("NER_GLINER_DIR")
	if dir == "" {
		t.Skip("NER_GLINER_DIR is not set (GLiNER is optional, it is large)")
	}
	return model{dir: dir, onnx: onnx, kind: "gliner"}
}

// lockedBuffer is a bytes.Buffer safe for use as process stderr.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type helper struct {
	t      *testing.T
	cmd    *exec.Cmd
	socket string
	client *http.Client
	stderr *lockedBuffer
	sha    string
	// exitErr is how the process ended, set by stop.
	exitErr error
}

// start launches the helper with extra flags. prefix wraps the command (for
// example unshare), and is empty for a plain start.
func start(t *testing.T, m model, prefix []string, extra ...string) *helper {
	t.Helper()
	ort := need(t, "NER_ORT_DIR")
	sockDir, err := os.MkdirTemp("", "ner-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(sockDir); err != nil {
			t.Logf("cleanup: %v", err)
		}
	})
	socket := filepath.Join(sockDir, "ner.sock")
	args := append(append([]string{}, prefix...), binary,
		"-socket", socket, "-model-dir", m.dir, "-onnx", m.onnx, "-kind", m.kind, "-ort-dir", ort,
		"-workers", "2", "-threads", "2", "-model-name", "it")
	args = append(args, extra...)
	h := &helper{t: t, socket: socket, stderr: &lockedBuffer{}}
	h.cmd = exec.Command(args[0], args[1:]...)
	// A minimal environment: the helper must not inherit CI secrets.
	h.cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "VOIDLLM_NER_TOKEN=" + token}
	h.cmd.Stderr = h.stderr
	h.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := h.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.stop)
	ready := make(chan string, 1)
	go func() {
		line, err := bufio.NewReader(out).ReadString('\n')
		if err != nil {
			ready <- ""
			return
		}
		ready <- strings.TrimSpace(line)
	}()
	select {
	case line := <-ready:
		sha, ok := strings.CutPrefix(line, "ready ")
		if !ok {
			t.Fatalf("helper did not become ready: %q\nstderr: %s", line, h.stderr.String())
		}
		h.sha = sha
	case <-time.After(3 * time.Minute):
		t.Fatalf("helper did not become ready in time\nstderr: %s", h.stderr.String())
	}
	h.client = &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}
	return h
}

func (h *helper) stop() {
	if h.cmd.Process == nil {
		return
	}
	// Signal the whole process group: a wrapper such as strace would not
	// forward the signal to the helper.
	if err := syscall.Kill(-h.cmd.Process.Pid, syscall.SIGTERM); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		if h.exitErr = h.cmd.Wait(); h.exitErr != nil {
			h.t.Logf("helper exit: %v", h.exitErr)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		if err := syscall.Kill(-h.cmd.Process.Pid, syscall.SIGKILL); err != nil {
			h.t.Logf("kill helper: %v", err)
		}
		<-done
	}
}

type detectResp struct {
	Model string       `json:"model"`
	Spans []spans.Span `json:"spans"`
}

type detectBody struct {
	Texts    []string `json:"texts"`
	Labels   []string `json:"labels,omitempty"`
	MinScore *float64 `json:"min_score,omitempty"`
}

func (h *helper) post(auth string, body detectBody) (int, []byte) {
	h.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		h.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, "http://ner/v1/detect", bytes.NewReader(raw))
	if err != nil {
		h.t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("post: %v\nstderr: %s", err, h.stderr.String())
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			h.t.Logf("close body: %v", err)
		}
	}()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	return resp.StatusCode, data
}

// detect posts an authorized request, requires 200 and validates the spans
// against the proxy rules of design 4.1.
func (h *helper) detect(texts []string, labels []string, minScore float64) []spans.Span {
	h.t.Helper()
	status, data := h.post("Bearer "+token, detectBody{Texts: texts, Labels: labels, MinScore: &minScore})
	if status != http.StatusOK {
		h.t.Fatalf("detect status %d: %s", status, data)
	}
	var resp detectResp
	if err := json.Unmarshal(data, &resp); err != nil {
		h.t.Fatalf("decode: %v", err)
	}
	if !strings.HasPrefix(resp.Model, "it@sha256:") || !strings.HasSuffix(resp.Model, h.sha) {
		h.t.Fatalf("model id %q does not match sha %q", resp.Model, h.sha)
	}
	if err := spans.Validate(texts, resp.Spans); err != nil {
		h.t.Fatalf("contract violation: %v", err)
	}
	for _, sp := range resp.Spans {
		if sp.Score < minScore {
			h.t.Fatalf("span below min_score: %+v", sp)
		}
	}
	return resp.Spans
}

// covers reports whether a span of the given type includes want within text.
func covers(texts []string, found []spans.Span, index int, typ, want string) bool {
	for _, sp := range found {
		if sp.Index == index && sp.Type == typ && strings.Contains(texts[index][sp.Start:sp.End], want) {
			return true
		}
	}
	return false
}
