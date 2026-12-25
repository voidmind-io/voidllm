package ner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
)

// lockedBuffer is a bytes.Buffer safe for concurrent log writes.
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

// shortDir returns a short temporary directory: Unix socket paths are limited
// to about 100 bytes, and t.TempDir includes the test name.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "n")
	if err != nil {
		t.Fatalf("mkdir temp: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove temp dir: %v", err)
		}
	})
	return dir
}

// newSupervisor returns a supervisor for the fake helper with fast timings.
func newSupervisor(t *testing.T, m *nertest.Model, log *slog.Logger) (*Supervisor, string) {
	t.Helper()
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	socketDir := filepath.Join(shortDir(t), "ner")
	sup := NewSupervisor(SupervisorOptions{
		Binary:        fakeHelper,
		ModelDir:      m.Dir,
		ModelKind:     "tokcls",
		ModelFile:     "model.onnx",
		ORTDir:        "/ort",
		Workers:       2,
		Threads:       3,
		SocketDir:     socketDir,
		Labels:        []string{"PERSON", "ORG"},
		MinScore:      0.5,
		StartTimeout:  3 * time.Second,
		StopGrace:     2 * time.Second,
		ProbeInterval: 50 * time.Millisecond,
		BackoffMin:    20 * time.Millisecond,
		BackoffMax:    100 * time.Millisecond,
	}, log)
	return sup, socketDir
}

func stopSupervisor(t *testing.T, sup *Supervisor) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sup.Stop(ctx); err != nil {
		t.Errorf("Stop: %v", err)
	}
}

func TestSupervisor_StartReadyAndStop(t *testing.T) {
	// The environment of the helper is checked, so no setting of the machine
	// that runs the test may reach it.
	t.Setenv(stuckTimeoutEnv, "")
	m := nertest.NewModel(t)
	sup, socketDir := newSupervisor(t, m, nil)
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	client, sha, ok := sup.current()
	if !ok || client == nil || sha != strings.Repeat("ab", 32) {
		t.Fatalf("current = %v %q %v", client, sha, ok)
	}
	if !sup.Ready(context.Background()) {
		t.Error("Ready = false for a running helper")
	}

	args := m.Read(t, "args")
	for _, want := range []string{"-socket ", "-token-file ", "-model-dir " + m.Dir, "-kind tokcls", "-onnx model.onnx", "-ort-dir /ort", "-workers 2", "-threads 3", "-parent-pid " + strconv.Itoa(os.Getpid())} {
		if !strings.Contains(args, want) {
			t.Errorf("helper args %q lack %q", args, want)
		}
	}
	if got := strings.TrimSpace(m.Read(t, "dirmode")); got != "700" {
		t.Errorf("session directory mode = %s, want 700", got)
	}
	if got := strings.TrimSpace(m.Read(t, "tokenmode")); got != "600" {
		t.Errorf("token file mode = %s, want 600", got)
	}
	info, err := os.Stat(socketDir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("socket directory: %v %v", info, err)
	}
	// Own process group: group id equals the helper's pid.
	var pgid, pid int
	if _, err := fmt.Sscan(m.Read(t, "pgid"), &pgid, &pid); err != nil || pgid != pid {
		t.Errorf("helper process group %d, pid %d (%v)", pgid, pid, err)
	}
	env := strings.Split(strings.TrimSpace(m.Read(t, "env")), "\n")
	for _, e := range env {
		if !strings.HasPrefix(e, "PATH=") && e != "ORT_DISABLE_TELEMETRY=1" {
			t.Errorf("helper environment holds %q, want PATH and the telemetry switch only", strings.SplitN(e, "=", 2)[0])
		}
	}
	if !slices.Contains(env, "ORT_DISABLE_TELEMETRY=1") {
		t.Errorf("helper environment misses ORT_DISABLE_TELEMETRY=1")
	}

	stopSupervisor(t, sup)
	if _, _, ok := sup.current(); ok {
		t.Error("helper still current after Stop")
	}
	entries, err := os.ReadDir(socketDir)
	if err != nil {
		t.Fatalf("read socket dir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("socket directory still holds %d entries after Stop", len(entries))
	}
	if sup.Ready(context.Background()) {
		t.Error("Ready = true after Stop")
	}
}

func TestSupervisor_StartFailure(t *testing.T) {
	cases := []struct {
		mode string
	}{{"down"}}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			m := nertest.NewModel(t)
			m.SetMode(t, tc.mode)
			buf := &lockedBuffer{}
			sup, _ := newSupervisor(t, m, slog.New(slog.NewJSONHandler(buf, nil)))
			err := sup.Start(context.Background())
			if err == nil {
				stopSupervisor(t, sup)
				t.Fatal("Start succeeded for a helper that exits at start")
			}
			if !strings.Contains(err.Error(), "onnx_missing") {
				t.Errorf("error %q does not carry the status code", err)
			}
			logs := buf.String()
			if strings.Contains(logs, "no .onnx file") || strings.Contains(logs, "voidllm-ner failed") {
				t.Errorf("helper stderr text reached the log: %s", logs)
			}
			if !strings.Contains(logs, "onnx_missing") {
				t.Errorf("status code missing from the log: %s", logs)
			}
		})
	}
}

func TestSupervisor_StartTimeout(t *testing.T) {
	m := nertest.NewModel(t)
	m.SetMode(t, "noready")
	sup, _ := newSupervisor(t, m, nil)
	sup.opts.StartTimeout = 300 * time.Millisecond
	sup.opts.StopGrace = time.Second
	begin := time.Now()
	if err := sup.Start(context.Background()); err == nil {
		stopSupervisor(t, sup)
		t.Fatal("Start succeeded for a helper that never prints ready")
	}
	if time.Since(begin) > 5*time.Second {
		t.Errorf("Start took %v", time.Since(begin))
	}
}

func TestSupervisor_BinaryMissing(t *testing.T) {
	m := nertest.NewModel(t)
	sup, _ := newSupervisor(t, m, nil)
	sup.opts.Binary = filepath.Join(shortDir(t), "does-not-exist")
	if err := sup.Start(context.Background()); err == nil {
		t.Fatal("Start succeeded without a helper binary")
	}
}

func TestSupervisor_RestartAfterCrash(t *testing.T) {
	m := nertest.NewModel(t)
	m.SetMode(t, "crash")
	m.SetNames(t, "PERSON\tAnna Berger\t0.95")
	sup, _ := newSupervisor(t, m, nil)
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopSupervisor(t, sup)
	svc := newService(sup, ServiceOptions{Timeout: 2 * time.Second})

	// The first request crashes the helper.
	if _, err := svc.Detect(context.Background(), "org", []string{"Anna Berger schreibt"}); err == nil {
		t.Fatal("Detect succeeded while the helper crashed")
	}
	deadline := time.Now().Add(5 * time.Second)
	for m.Starts(t) < 2 || !sup.Ready(context.Background()) {
		if time.Now().After(deadline) {
			t.Fatalf("helper not restarted: starts=%d", m.Starts(t))
		}
		time.Sleep(20 * time.Millisecond)
	}
	spans, err := svc.Detect(context.Background(), "org", []string{"Anna Berger schreibt"})
	if err != nil {
		t.Fatalf("Detect after restart: %v", err)
	}
	if len(spans) != 1 || len(spans[0]) != 1 || spans[0][0].Type != "NAME" {
		t.Errorf("spans after restart = %+v", spans)
	}
}

// A helper that ends itself because its model hangs is logged with that code
// and started again.
func TestSupervisor_RestartsAStuckHelper(t *testing.T) {
	m := nertest.NewModel(t)
	m.SetMode(t, "stuck")
	logs := &lockedBuffer{}
	sup, _ := newSupervisor(t, m, slog.New(slog.NewTextHandler(logs, nil)))
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopSupervisor(t, sup)
	svc := newService(sup, ServiceOptions{Timeout: 2 * time.Second})

	if _, err := svc.Detect(context.Background(), "org", []string{"text"}); err == nil {
		t.Fatal("Detect succeeded while the helper ended itself")
	}
	deadline := time.After(4 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for m.Starts(t) < 2 || !sup.Ready(context.Background()) {
		select {
		case <-deadline:
			t.Fatalf("helper not restarted: starts=%d", m.Starts(t))
		case <-tick.C:
		}
	}
	out := logs.String()
	for _, want := range []string{`msg="ner helper exited" reason=inference_stuck exit_code=1`, "restarting"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q: %s", want, out)
		}
	}
}

// A failure of a request that an earlier helper was sent says nothing about
// the current one, and a report still queued for that one takes no place of
// its successor's.
func TestSupervisor_LateFailureOfAnEarlierHelper(t *testing.T) {
	t.Parallel()
	earlier := &instance{client: &Client{}, suspect: make(chan struct{}, 1)}
	current := &instance{client: &Client{}, suspect: make(chan struct{}, 1)}
	sup := &Supervisor{}
	sup.reportFailure(current.client, errTransport)
	sup.cur.Store(earlier)
	sup.reportFailure(earlier.client, errTransport)
	sup.cur.Store(current)
	sup.reportFailure(earlier.client, errTransport)
	if len(current.suspect) != 0 {
		t.Fatal("a suspicion without a current helper or of an earlier one")
	}
	sup.reportFailure(current.client, errTransport)
	if len(current.suspect) != 1 {
		t.Fatal("no suspicion of the current helper")
	}
}

// The failure of a replacement is acted on, also while a report about the
// helper before it is still queued.
func TestSupervisor_ReplacementIsProbedAfterAQueuedReport(t *testing.T) {
	m := nertest.NewModel(t)
	sup, _ := newSupervisor(t, m, nil)
	// Only a suspicion probes within this test.
	sup.opts.ProbeInterval = time.Hour
	sup.opts.ProbeTimeout = 300 * time.Millisecond
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopSupervisor(t, sup)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	until := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.After(4 * time.Second)
		for !cond() {
			select {
			case <-deadline:
				t.Fatalf("timed out waiting for %s: starts=%d", what, m.Starts(t))
			case <-tick.C:
			}
		}
	}
	first := sup.cur.Load()
	// Every probe fails from here on, so a suspicion restarts the helper.
	m.SetMode(t, "hang")
	sup.reportFailure(first.client, errTransport)
	until("the first helper to go", func() bool { return sup.cur.Load() != first })
	m.SetMode(t, "ok")
	until("the replacement", func() bool { return sup.cur.Load() != nil })
	// The loop of the first helper is gone: this one stays queued.
	first.suspect <- struct{}{}
	second, starts := sup.cur.Load(), m.Starts(t)
	m.SetMode(t, "hang")
	sup.reportFailure(second.client, errTransport)
	until("the replacement to be probed", func() bool { return m.Starts(t) > starts })
}

// The limit of one model run reaches the helper through its environment.
func TestSupervisor_HelperEnvStuckTimeout(t *testing.T) {
	sup := NewSupervisor(SupervisorOptions{}, slog.New(slog.DiscardHandler))
	t.Setenv(stuckTimeoutEnv, "")
	if env := sup.helperEnv(); len(env) != 2 {
		t.Errorf("env without the setting: %d entries", len(env))
	}
	t.Setenv(stuckTimeoutEnv, "3m")
	if env := sup.helperEnv(); !slices.Contains(env, stuckTimeoutEnv+"=3m") {
		t.Errorf("env lacks the setting: %v", env)
	}
}

func TestSupervisor_ReadyReportsDownWhileRestarting(t *testing.T) {
	m := nertest.NewModel(t)
	m.SetMode(t, "crash")
	sup, _ := newSupervisor(t, m, nil)
	sup.opts.BackoffMin = 500 * time.Millisecond
	sup.opts.BackoffMax = time.Second
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopSupervisor(t, sup)
	svc := newService(sup, ServiceOptions{})
	if _, err := svc.Detect(context.Background(), "org", []string{"Text"}); err == nil {
		t.Fatal("Detect succeeded while the helper crashed")
	}
	deadline := time.Now().Add(3 * time.Second)
	for sup.Ready(context.Background()) {
		if time.Now().After(deadline) {
			t.Fatal("Ready stayed true after the helper crashed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPrepareSocketDir(t *testing.T) {
	base := shortDir(t)
	t.Run("creates with mode 0700", func(t *testing.T) {
		dir := filepath.Join(base, "a", "b")
		got, err := prepareSocketDir(dir)
		if err != nil {
			t.Fatalf("prepareSocketDir: %v", err)
		}
		info, err := os.Stat(got)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("mode = %v, err %v", info, err)
		}
	})
	t.Run("rejects an open directory", func(t *testing.T) {
		dir := filepath.Join(base, "open")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareSocketDir(dir); err == nil {
			t.Error("accepted a directory open to group and others")
		}
	})
	t.Run("rejects a file", func(t *testing.T) {
		file := filepath.Join(base, "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareSocketDir(file); err == nil {
			t.Error("accepted a regular file")
		}
	})
	t.Run("rejects an empty and a too long path", func(t *testing.T) {
		if _, err := prepareSocketDir(""); err == nil {
			t.Error("accepted an empty path")
		}
		if _, err := prepareSocketDir(filepath.Join(base, strings.Repeat("x", 100))); err == nil {
			t.Error("accepted a path that cannot hold a socket")
		}
	})
}

func TestWriteTokenFile(t *testing.T) {
	dir := shortDir(t)
	path := filepath.Join(dir, "token")
	tok, err := writeTokenFile(path)
	if err != nil {
		t.Fatalf("writeTokenFile: %v", err)
	}
	if len(tok) != 64 {
		t.Errorf("token length = %d, want 64 hex characters", len(tok))
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("token file mode = %v, err %v", info, err)
	}
	if b, _ := os.ReadFile(path); strings.TrimSpace(string(b)) != tok {
		t.Error("token file content differs from the token")
	}
	if _, err := writeTokenFile(path); err == nil {
		t.Error("existing token file was overwritten (O_EXCL)")
	}
	other, err := writeTokenFile(filepath.Join(dir, "token2"))
	if err != nil || other == tok {
		t.Errorf("tokens are not random: %q %q (%v)", tok, other, err)
	}
}

func TestEachLine(t *testing.T) {
	long := strings.Repeat("x", 3*maxLineBytes)
	input := "first\n" + long + "\nthird\n" + strings.Repeat("y", maxLineBytes+1) + "\nlast"
	var got []string
	eachLine(strings.NewReader(input), func(l string) { got = append(got, l) })
	want := []string{"first", "third", "last"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("lines = %q, want %q", got, want)
	}
}

func TestStderrClassification(t *testing.T) {
	cases := map[string]string{
		`{"msg":"voidllm-ner failed","error":"open model: several .onnx files found, select one with the onnx option"}`:       "onnx_ambiguous",
		`{"msg":"voidllm-ner failed","error":"another helper already holds the socket lock: x"}`:                              "socket_locked",
		`{"msg":"voidllm-ner failed","error":"open model: start onnx runtime: library not found"}`:                            "ort_unavailable",
		`{"msg":"voidllm-ner failed","error":"open model: load gliner model: boom"}`:                                          "model_load_failed",
		`{"msg":"voidllm-ner failed","error":"a bearer token is required"}`:                                                   "token_invalid",
		`{"msg":"voidllm-ner failed","error":"inference_stuck","run_ms":61000,"limit_ms":60000}`:                              "inference_stuck",
		`{"msg":"voidllm-ner failed","error":"stuck timeout must be positive"}`:                                               "stuck_timeout_invalid",
		`{"msg":"voidllm-ner ready","model":"x"}`:                                                                             "",
		`{"msg":"voidllm-ner failed","error":"something nobody anticipated with a name like Anna Berger and a private text"}`: "",
	}
	for line, want := range cases {
		var code atomic.Value
		scanStderr(strings.NewReader(line+"\n"), &code)
		got, _ := code.Load().(string)
		if got != want {
			t.Errorf("%q classified as %q, want %q", line, got, want)
		}
	}
}

func TestSupervisor_DropsUnsupportedLabels(t *testing.T) {
	m := nertest.NewModel(t)
	m.SetLabels(t, "PERSON,ORG")
	m.SetNames(t, "PERSON\tAnna Berger\t0.95")
	sup, _ := newSupervisor(t, m, nil)
	sup.opts.Labels = []string{"PERSON", "ORG", "LOCATION", "ADDRESS"}
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopSupervisor(t, sup)
	client, _, ok := sup.current()
	if !ok || strings.Join(client.labels, ",") != "PERSON,ORG" {
		t.Errorf("client labels = %v", client)
	}
}

func TestSupervisor_StartFailsWithoutCommonLabels(t *testing.T) {
	m := nertest.NewModel(t)
	m.SetLabels(t, "DATE")
	sup, _ := newSupervisor(t, m, nil)
	if err := sup.Start(context.Background()); err == nil {
		stopSupervisor(t, sup)
		t.Fatal("Start succeeded although the model supports none of the labels")
	}
}

func TestProbeTracker(t *testing.T) {
	tr := &probeTracker{limit: 3}
	errProbe := errors.New("probe failed")
	if down, restart := tr.observe(nil, nil); down || restart {
		t.Error("a successful probe reported a problem")
	}
	for i := 1; i <= 2; i++ {
		if down, restart := tr.observe(errProbe, nil); down || restart {
			t.Errorf("failure %d marked the helper down", i)
		}
	}
	if down, restart := tr.observe(nil, nil); down || restart {
		t.Error("success after two failures reported a problem")
	}
	// The counter was reset by the success.
	for i := 1; i <= 2; i++ {
		if down, _ := tr.observe(errProbe, nil); down {
			t.Errorf("failure %d after a reset marked the helper down", i)
		}
	}
	if down, restart := tr.observe(errProbe, nil); !down || !restart {
		t.Error("the third consecutive failure did not mark the helper down and restart it")
	}
	// A canceled parent context says nothing about the helper.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tr2 := &probeTracker{limit: 1}
	if down, restart := tr2.observe(context.Canceled, canceled); down || restart {
		t.Error("a canceled probe counted as a failure")
	}
	if down, _ := tr2.observe(context.DeadlineExceeded, context.Background()); !down {
		t.Error("a probe that timed out against a live parent did not count")
	}
}

func TestSupervisor_ReadyIsTheLastKnownStateAndNeverProbes(t *testing.T) {
	m := nertest.NewModel(t)
	sup, _ := newSupervisor(t, m, nil)
	sup.opts.ProbeInterval = time.Hour // only the explicit state counts
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopSupervisor(t, sup)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 20; i++ {
		if !sup.Ready(canceled) {
			t.Fatal("Ready with a canceled context cleared the shared instance")
		}
	}
	if _, _, ok := sup.current(); !ok {
		t.Error("the instance was cleared")
	}
}

func TestSupervisor_SlowReadinessIsNotDownUntilConsecutiveFailures(t *testing.T) {
	m := nertest.NewModel(t)
	sup, _ := newSupervisor(t, m, nil)
	sup.opts.ProbeInterval = 20 * time.Millisecond
	sup.opts.ProbeTimeout = 60 * time.Millisecond
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopSupervisor(t, sup)
	m.SetMode(t, "slowready:400ms")
	// Within two intervals the helper must still be reported up.
	time.Sleep(100 * time.Millisecond)
	if !sup.Ready(context.Background()) {
		t.Error("the helper was marked down after fewer than three failed probes")
	}
	deadline := time.Now().Add(5 * time.Second)
	for m.Starts(t) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("an unresponsive helper was never restarted")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestProbeTracker_SuspectFlipsAtTheFirstFailedProbe(t *testing.T) {
	tr := &probeTracker{limit: 3}
	tr.suspect()
	if down, restart := tr.observe(errors.New("probe failed"), nil); !down || !restart {
		t.Error("a failed probe after a failed request did not mark the helper down")
	}
	tr2 := &probeTracker{limit: 3}
	tr2.suspect()
	if down, _ := tr2.observe(nil, nil); down {
		t.Error("a successful probe after a failed request marked the helper down")
	}
	if down, _ := tr2.observe(errors.New("probe failed"), nil); down {
		t.Error("the suspicion was not cleared by the successful probe")
	}
}

func TestSupervisor_HungHelperFlipsToDownWithinOneProbeTimeout(t *testing.T) {
	m := nertest.NewModel(t)
	sup, _ := newSupervisor(t, m, nil)
	sup.opts.ProbeInterval = time.Hour // only the report of a failed request can trigger the probe
	sup.opts.ProbeTimeout = 300 * time.Millisecond
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopSupervisor(t, sup)
	svc := newService(sup, ServiceOptions{Timeout: 200 * time.Millisecond})
	if _, err := svc.Detect(context.Background(), "org", []string{"Anna"}); err != nil {
		t.Fatalf("Detect on a healthy helper: %v", err)
	}
	m.SetMode(t, "hang")
	begin := time.Now()
	if _, err := svc.Detect(context.Background(), "org", []string{"Berta"}); err == nil {
		t.Fatal("Detect succeeded on a hung helper")
	}
	for sup.Ready(context.Background()) {
		if time.Since(begin) > 3*time.Second {
			t.Fatal("a hung helper was still reported ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if took := time.Since(begin); took > 2*time.Second {
		t.Errorf("flipped to down after %v, want about the request timeout plus one probe timeout", took)
	}
	// Even a request that needs no helper call is refused now.
	if _, err := svc.Detect(context.Background(), "org", nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("an empty request after the flip = %v, want ErrUnavailable", err)
	}
}

func TestSupervisor_AHealthyRequestFailureDoesNotMarkItDown(t *testing.T) {
	m := nertest.NewModel(t)
	m.SetMode(t, "status500")
	sup, _ := newSupervisor(t, m, nil)
	sup.opts.ProbeInterval = time.Hour
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopSupervisor(t, sup)
	svc := newService(sup, ServiceOptions{Timeout: time.Second})
	if _, err := svc.Detect(context.Background(), "org", []string{"Anna"}); err == nil {
		t.Fatal("Detect succeeded with a failing helper")
	}
	time.Sleep(200 * time.Millisecond)
	if !sup.Ready(context.Background()) {
		t.Error("a helper that answers its probe was marked down because one request failed")
	}
}

func TestSupervisorStartAfterStopCreatesNoSocketDir(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "sock")
	s := NewSupervisor(SupervisorOptions{Binary: fakeHelper, SocketDir: dir, ModelDir: "/m", ModelKind: "tokcls"}, slog.New(slog.DiscardHandler))
	if err := s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); !errors.Is(err, errStopped) {
		t.Fatalf("Start after Stop = %v, want errStopped", err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("socket directory was created")
	}
}
