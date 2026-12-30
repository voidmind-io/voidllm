package ner

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/voidmind-io/voidllm/internal/metrics"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/internal/recovery"
)

// errStopped is returned by Start after Stop.
var errStopped = errors.New("ner helper supervisor is stopped")

// deviceCUDA is the device value of SupervisorOptions that uses an NVIDIA
// GPU.
const deviceCUDA = "cuda"

// ErrDeviceUnavailable reports that the helper cannot use the configured
// device.
var ErrDeviceUnavailable = errors.New("ner helper cannot use the gpu")

// errUnsupported is returned when the managed helper is requested on a
// platform without process groups or Unix file ownership.
var errUnsupported = errors.New("managed ner helper is not supported on this platform")

// Defaults of SupervisorOptions.
const (
	defaultStartTimeout  = 2 * time.Minute
	defaultStopGrace     = 10 * time.Second
	defaultProbeInterval = 10 * time.Second
	defaultBackoffMin    = time.Second
	defaultBackoffMax    = 30 * time.Second
	// stableRun is how long a helper must run before the restart backoff is
	// reset.
	stableRun = time.Minute
	// probeFailuresBeforeDown is the number of consecutive failed health
	// probes after which a helper is marked down and, if still alive,
	// restarted. One slow answer under load is not a failure of the helper.
	probeFailuresBeforeDown = 3
	// defaultProbeTimeout bounds one health probe; generous, because a probe
	// competes with a large batch for the CPU.
	defaultProbeTimeout = 5 * time.Second
	// maxSocketDirLen keeps the full socket path below the 104 byte limit of
	// Unix socket addresses.
	maxSocketDirLen = 60
)

// stuckTimeoutEnv names the environment variable with the longest one model
// run may take before the helper ends itself. VoidLLM passes it on.
const stuckTimeoutEnv = "VOIDLLM_NER_STUCK_TIMEOUT"

// readyLineRe matches the line the helper prints once it is ready.
var readyLineRe = regexp.MustCompile(`^ready ([0-9a-f]{64})$`)

// SupervisorOptions configures the managed helper.
type SupervisorOptions struct {
	// Binary is the helper executable (a path or a name found on PATH).
	Binary string
	// ModelDir is the model directory handed to the helper.
	ModelDir string
	// ModelFile is the ONNX file relative to ModelDir; empty lets the helper
	// pick the only one.
	ModelFile string
	// ModelKind is "tokcls" or "gliner".
	ModelKind string
	// ExpectModelSHA is the model hash the helper must compute over the files
	// it loads; empty skips the check (custom models).
	ExpectModelSHA string
	// ORTDir is the directory with libonnxruntime.so; empty keeps the helper
	// default.
	ORTDir string
	// Workers and Threads size the inference sessions; zero keeps the helper
	// default.
	Workers, Threads int
	// Device is "cpu" (also the empty value) or "cuda". With "cuda" the helper
	// uses the GPU with number GPUID or does not start.
	Device string
	GPUID  int
	// SocketDir is the directory for the per-start socket directories.
	SocketDir string
	// Labels are the labels to ask for; the ones the model does not support
	// are dropped at start. MinScore is the minimum span score.
	Labels   []string
	MinScore float64
	// StartTimeout bounds the wait for the ready line. Default 2m.
	StartTimeout time.Duration
	// StopGrace is how long the helper gets after SIGTERM. Default 10s.
	StopGrace time.Duration
	// ProbeInterval is the health probe period. Default 10s.
	ProbeInterval time.Duration
	// ProbeTimeout bounds one health probe. Default 5s.
	ProbeTimeout time.Duration
	// BackoffMin and BackoffMax bound the restart delay. Defaults 1s and 30s.
	BackoffMin, BackoffMax time.Duration
}

// instance is one ready helper process.
type instance struct {
	client *Client
	sha    string
	// suspect carries reports of failed requests of a managed helper to its
	// instance loop. Every helper has its own, so a report that was still
	// queued when it ended cannot take the place of one about its successor.
	suspect chan struct{}
}

// Supervisor starts the helper, keeps it running and reports its state. The
// helper runs in its own process group with a minimal environment and a random
// bearer token that only exists in a 0600 file inside a 0700 directory. Helper
// output is never logged; only fixed status codes are.
type Supervisor struct {
	opts SupervisorOptions
	log  *slog.Logger

	cur atomic.Pointer[instance]

	// mu guards cancel and stopped, so a Stop that races with a Start in
	// another goroutine can neither miss the helper nor leave one behind.
	mu       sync.Mutex
	stopped  bool
	cancel   context.CancelFunc
	done     chan struct{}
	first    chan error
	firstOne sync.Once
}

// NewSupervisor returns a supervisor; call Start to run the helper.
func NewSupervisor(opts SupervisorOptions, log *slog.Logger) *Supervisor {
	if opts.StartTimeout <= 0 {
		opts.StartTimeout = defaultStartTimeout
	}
	if opts.StopGrace <= 0 {
		opts.StopGrace = defaultStopGrace
	}
	if opts.ProbeInterval <= 0 {
		opts.ProbeInterval = defaultProbeInterval
	}
	if opts.ProbeTimeout <= 0 {
		opts.ProbeTimeout = defaultProbeTimeout
	}
	if opts.BackoffMin <= 0 {
		opts.BackoffMin = defaultBackoffMin
	}
	if opts.BackoffMax < opts.BackoffMin {
		opts.BackoffMax = max(defaultBackoffMax, opts.BackoffMin)
	}
	return &Supervisor{opts: opts, log: log, done: make(chan struct{}), first: make(chan error, 1)}
}

// Start prepares the socket directory, starts the helper and waits until it
// is ready. A helper that cannot start the first time is a configuration
// error and is returned; afterwards the supervisor restarts a helper that
// exits, with exponential backoff, until Stop is called.
//
// When the supervision of the first start itself fails (recovery.ErrRecovered),
// Start returns nil although no helper is ready yet. The supervisor starts
// another one, and detection reports unavailable until one is ready.
func (s *Supervisor) Start(ctx context.Context) error {
	if !supported {
		return errUnsupported
	}
	bin, err := exec.LookPath(s.opts.Binary)
	if err != nil {
		return fmt.Errorf("find ner helper binary: %w", err)
	}
	if s.isStopped() {
		return errStopped
	}
	_, statErr := os.Stat(s.opts.SocketDir)
	existed := statErr == nil
	dir, err := prepareSocketDir(s.opts.SocketDir)
	if err != nil {
		return err
	}
	s.opts.SocketDir = dir
	s.opts.Binary = bin

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		if !existed {
			if rmErr := os.Remove(dir); rmErr != nil {
				return errors.Join(errStopped, fmt.Errorf("remove socket directory: %w", rmErr))
			}
		}
		return errStopped
	}
	runCtx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.mu.Unlock()
	go s.loop(runCtx)

	select {
	case err := <-s.first:
		if err != nil {
			cancel()
			<-s.done
			return err
		}
		return nil
	case <-ctx.Done():
		cancel()
		<-s.done
		return fmt.Errorf("start ner helper: %w", ctx.Err())
	}
}

// isStopped reports whether Stop has been called.
func (s *Supervisor) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

// Stop terminates the helper (SIGTERM, then SIGKILL after the grace period),
// removes its socket directory and waits for the supervisor to finish. It is
// safe to call more than once.
func (s *Supervisor) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopped = true
	cancel := s.cancel
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop ner helper: %w", ctx.Err())
	}
}

// current returns the client and model SHA of a ready helper.
func (s *Supervisor) current() (*Client, string, bool) {
	inst := s.cur.Load()
	if inst == nil {
		return nil, "", false
	}
	return inst.client, inst.sha, true
}

// Ready reports the last known state of the helper, kept by the periodic
// probe and by the process watcher. It sends no probe and changes nothing, so
// a /readyz request, a canceled context or a slow helper under load can never
// mark the helper down.
func (s *Supervisor) Ready(_ context.Context) bool {
	return s.cur.Load() != nil
}

// probeTracker counts consecutive failed health probes. Only real failures
// count: a probe that ended because the parent context was canceled says
// nothing about the helper.
type probeTracker struct {
	limit     int
	failures  int
	suspected bool
}

// suspect records that a request to the helper failed at the transport level
// (it timed out or the connection broke). The next failed probe then marks
// the helper down at once instead of after the usual number of failures.
func (t *probeTracker) suspect() { t.suspected = true }

// observe records the outcome of one probe. parent is the context the probe
// derived its deadline from. It reports whether the helper must now be marked
// down and whether it must be restarted (both at the limit of consecutive
// failures).
func (t *probeTracker) observe(err error, parent context.Context) (down, restart bool) {
	if err == nil {
		t.failures = 0
		t.suspected = false
		return false, false
	}
	if parent != nil && parent.Err() != nil {
		return false, false
	}
	t.failures++
	if t.suspected || t.failures >= t.limit {
		return true, true
	}
	return false, false
}

// snapshot returns the last known state of the helper. A managed helper names
// no reason.
func (s *Supervisor) snapshot() (State, string) {
	if s.cur.Load() == nil {
		return StateUnavailable, ""
	}
	return StateReady, ""
}

// reportFailure tells the supervisor that a request to the helper failed. For
// a failure at the transport level the instance loop probes the helper at once
// and marks it down if the probe fails too. A late failure of an earlier
// helper than the current one is ignored. It never blocks.
func (s *Supervisor) reportFailure(client *Client, err error) {
	// A busy helper is there: a suspicion would probe it and could restart it
	// under load.
	if !errors.Is(err, errTransport) || errors.Is(err, errBusy) {
		return
	}
	inst := s.cur.Load()
	if inst == nil || inst.client != client {
		return
	}
	select {
	case inst.suspect <- struct{}{}:
	default:
	}
}

// setFirst reports the result of the first start once.
func (s *Supervisor) setFirst(err error) {
	s.firstOne.Do(func() { s.first <- err })
}

// loop runs helper instances until ctx is canceled.
func (s *Supervisor) loop(ctx context.Context) {
	defer close(s.done)
	backoff := s.opts.BackoffMin
	for attempt := 0; ; attempt++ {
		started := time.Now()
		_, err := recovery.Value(s.log, "pii.ner_supervisor", func() (struct{}, error) {
			return struct{}{}, s.runOnce(ctx)
		})
		if ctx.Err() != nil {
			s.setFirst(fmt.Errorf("start ner helper: %w", ctx.Err()))
			return
		}
		if attempt == 0 {
			// The first start failed: that is a configuration problem, not a
			// transient one. A recovered failure says nothing about the
			// configuration, so it is retried like a later one.
			if errors.Is(err, recovery.ErrRecovered) {
				err = nil
			}
			s.setFirst(err)
			if err != nil {
				return
			}
		}
		if time.Since(started) >= stableRun {
			backoff = s.opts.BackoffMin
		}
		s.log.LogAttrs(ctx, slog.LevelWarn, "ner helper stopped, restarting",
			slog.Duration("backoff", backoff),
		)
		metrics.PIINERHelperRestartsTotal.Inc()
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, s.opts.BackoffMax)
	}
}

// helperArgs builds the command line of the helper.
func (s *Supervisor) helperArgs(sock, tokenFile string) []string {
	args := []string{"-socket", sock, "-token-file", tokenFile, "-model-dir", s.opts.ModelDir, "-kind", s.opts.ModelKind,
		"-parent-pid", strconv.Itoa(os.Getpid())}
	if s.opts.ModelFile != "" {
		args = append(args, "-onnx", s.opts.ModelFile)
	}
	if s.opts.ExpectModelSHA != "" {
		args = append(args, "-expect-model-sha", s.opts.ExpectModelSHA)
	}
	if s.opts.ORTDir != "" {
		args = append(args, "-ort-dir", s.opts.ORTDir)
	}
	if s.opts.Workers > 0 {
		args = append(args, "-workers", strconv.Itoa(s.opts.Workers))
	}
	if s.opts.Threads > 0 {
		args = append(args, "-threads", strconv.Itoa(s.opts.Threads))
	}
	return append(args, s.deviceArgs()...)
}

// deviceArgs returns the flags that put the helper on the GPU; none for the
// CPU, the helper default.
func (s *Supervisor) deviceArgs() []string {
	if s.opts.Device != deviceCUDA {
		return nil
	}
	return []string{"-device", deviceCUDA, "-gpu-id", strconv.Itoa(s.opts.GPUID)}
}

// helperEnv builds the environment of the helper: PATH, the switch that keeps
// ONNX Runtime from setting up its telemetry, which a helper older than
// VoidLLM does not set itself, and the limit of one model run when the
// operator set it. With the GPU also the variables that decide
// where the NVIDIA libraries are found, which cards are visible and how they
// are numbered, and where the driver keeps its compiled kernels, when VoidLLM
// has them.
func (s *Supervisor) helperEnv() []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "ORT_DISABLE_TELEMETRY=1"}
	// An environment variable and not a flag: an older helper ignores it.
	if v := os.Getenv(stuckTimeoutEnv); v != "" {
		env = append(env, stuckTimeoutEnv+"="+v)
	}
	if s.opts.Device != deviceCUDA {
		return env
	}
	for _, name := range []string{"LD_LIBRARY_PATH", "CUDA_VISIBLE_DEVICES", "CUDA_DEVICE_ORDER", "CUDA_CACHE_PATH"} {
		// A set but empty CUDA_VISIBLE_DEVICES hides every card, so it is
		// passed on too.
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// CheckDevice asks the helper, without a model, whether it can use the
// configured device, so that a GPU that cannot be used is found before a
// model is downloaded. For the CPU there is nothing to check. A failure wraps
// ErrDeviceUnavailable. It must not run concurrently with Start.
func (s *Supervisor) CheckDevice(ctx context.Context) error {
	if s.opts.Device != deviceCUDA {
		return nil
	}
	if !supported {
		return errUnsupported
	}
	args := append([]string{"-check-runtime"}, s.deviceArgs()...)
	if s.opts.ORTDir != "" {
		args = append(args, "-ort-dir", s.opts.ORTDir)
	}
	runCtx, cancel := context.WithTimeout(ctx, s.opts.StartTimeout)
	defer cancel()
	// The binary as configured and the directory of VoidLLM, like the start of
	// the helper itself, so that a relative wrapper works for both.
	cmd := exec.CommandContext(runCtx, s.opts.Binary, args...)
	cmd.Env = s.helperEnv()
	cmd.SysProcAttr = procAttr()
	cmd.Cancel = func() error { return signalGroup(cmd.Process.Pid, false) }
	cmd.WaitDelay = s.opts.StopGrace
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("helper stderr: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ner helper: %w", err)
	}
	var code atomic.Value
	scanStderr(stderr, &code)
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("check ner helper device: %w", ctx.Err())
		}
		reason, ok := code.Load().(string)
		if !ok {
			reason = "unknown"
		}
		return fmt.Errorf("%w (%s): %s", ErrDeviceUnavailable, reason, deviceHint)
	}
	return nil
}

// runOnce starts one helper, waits until it is ready, serves until it exits
// or ctx is canceled and cleans up. The returned error describes why the
// helper could not be started; it is nil when the helper ran and then ended.
func (s *Supervisor) runOnce(ctx context.Context) (err error) {
	dir, err := os.MkdirTemp(s.opts.SocketDir, "ner-")
	if err != nil {
		return fmt.Errorf("create helper directory: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			err = errors.Join(err, fmt.Errorf("remove helper directory: %w", rmErr))
		}
	}()
	token, err := writeTokenFile(filepath.Join(dir, "token"))
	if err != nil {
		return err
	}
	sock := filepath.Join(dir, "s.sock")

	cmd := exec.Command(s.opts.Binary, s.helperArgs(sock, filepath.Join(dir, "token"))...)
	cmd.Env = s.helperEnv()
	cmd.SysProcAttr = procAttr()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("helper stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("helper stderr: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ner helper: %w", err)
	}

	readyCh := make(chan string, 1)
	var readers sync.WaitGroup
	var code atomic.Value
	readers.Add(2)
	go func() {
		defer readers.Done()
		scanReady(stdout, readyCh)
	}()
	go func() {
		defer readers.Done()
		scanStderr(stderr, &code)
	}()
	exited := make(chan struct{})
	var waitErr error
	go func() {
		readers.Wait()
		waitErr = cmd.Wait()
		close(exited)
	}()
	terminate := func() {
		if err := signalGroup(cmd.Process.Pid, true); err != nil {
			s.log.LogAttrs(ctx, slog.LevelDebug, "ner helper sigterm failed")
		}
		select {
		case <-exited:
		case <-time.After(s.opts.StopGrace):
			if err := signalGroup(cmd.Process.Pid, false); err != nil {
				s.log.LogAttrs(ctx, slog.LevelDebug, "ner helper sigkill failed")
			}
			<-exited
		}
	}
	exitInfo := func() string {
		c, _ := code.Load().(string)
		if c == "" {
			c = "unknown"
		}
		return c
	}
	// Every ordinary return has ended the helper already. This ends it when the
	// supervision of it fails, so that a restart finds the socket free.
	defer func() {
		select {
		case <-exited:
		default:
			terminate()
		}
	}()

	var sha string
	select {
	case sha = <-readyCh:
	case <-exited:
		s.log.LogAttrs(ctx, slog.LevelError, "ner helper failed to start",
			slog.String("reason", exitInfo()), slog.Int("exit_code", exitCode(waitErr)))
		return startError(exitInfo())
	case <-time.After(s.opts.StartTimeout):
		terminate()
		s.log.LogAttrs(ctx, slog.LevelError, "ner helper start timed out")
		return errors.New("ner helper did not become ready in time")
	case <-ctx.Done():
		terminate()
		return nil
	}

	client := newClient(sock, token, s.opts.Labels, s.opts.MinScore)
	defer client.close()
	rctx, cancel := context.WithTimeout(ctx, defaultProbeTimeout)
	info, err := client.ready(rctx)
	cancel()
	if err != nil || info.sha != sha {
		terminate()
		return errors.New("ner helper readiness check failed")
	}
	dropped, err := client.restrictLabels(info.labels)
	if err != nil {
		terminate()
		s.log.LogAttrs(ctx, slog.LevelError, "ner model supports none of the configured labels")
		return errors.New("ner model supports none of the configured labels")
	}
	if len(dropped) > 0 {
		s.log.LogAttrs(ctx, slog.LevelWarn, "ner model does not support some configured labels",
			slog.Any("labels", dropped))
	}
	inst := &instance{client: client, sha: sha, suspect: make(chan struct{}, 1)}
	s.cur.Store(inst)
	defer func() {
		s.cur.Store(nil)
		metrics.PIINERUp.Set(0)
	}()
	metrics.PIINERUp.Set(1)
	s.setFirst(nil)
	s.log.LogAttrs(ctx, slog.LevelInfo, "ner helper ready", slog.String("model_sha256", sha))

	ticker := time.NewTicker(s.opts.ProbeInterval)
	defer ticker.Stop()
	tracker := &probeTracker{limit: probeFailuresBeforeDown}
	// probe asks the helper whether it is ready and acts on the answer. It
	// reports whether the helper must be restarted.
	probe := func() bool {
		pctx, pcancel := context.WithTimeout(ctx, s.opts.ProbeTimeout)
		_, perr := client.ready(pctx)
		pcancel()
		down, restart := tracker.observe(perr, ctx)
		if perr == nil {
			if s.cur.CompareAndSwap(nil, inst) {
				metrics.PIINERUp.Set(1)
			}
			return false
		}
		if down && s.cur.CompareAndSwap(inst, nil) {
			metrics.PIINERUp.Set(0)
		}
		if restart {
			s.log.LogAttrs(ctx, slog.LevelWarn, "ner helper unresponsive, restarting")
		}
		return restart
	}
	logExit := func() {
		s.log.LogAttrs(ctx, slog.LevelWarn, "ner helper exited",
			slog.String("reason", exitInfo()), slog.Int("exit_code", exitCode(waitErr)))
	}
	// restartNow ends an unresponsive helper. One that was already ending
	// itself, which also breaks the requests in flight, said why.
	restartNow := func() {
		terminate()
		if code.Load() != nil {
			logExit()
		}
	}
	for {
		select {
		case <-ctx.Done():
			terminate()
			return nil
		case <-exited:
			logExit()
			return nil
		case <-inst.suspect:
			tracker.suspect()
			if probe() {
				restartNow()
				return nil
			}
		case <-ticker.C:
			if probe() {
				restartNow()
				return nil
			}
		}
	}
}

// deviceHint says how to see why the GPU cannot be used; the error text of
// the helper is never logged.
const deviceHint = `run "voidllm-ner -check-runtime -device cuda" to see why`

// startError describes a helper that ended during start by its status code.
func startError(code string) error {
	switch code {
	case "gpu_unavailable":
		return fmt.Errorf("%w (%s): %s", ErrDeviceUnavailable, code, deviceHint)
	case "gpu_model_quantized":
		return fmt.Errorf("ner helper exited during start (%s): a quantized model runs partly on the CPU, use an FP32 model such as %s", code, modelstore.GPUModelID)
	}
	return fmt.Errorf("ner helper exited during start (%s)", code)
}

// exitCode returns the exit code of a finished process, or -1.
func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if err == nil {
		return 0
	}
	return -1
}

// maxLineBytes is the longest helper output line that is looked at; longer
// lines are skipped.
const maxLineBytes = 4096

// eachLine calls fn for every line of r that is at most maxLineBytes long and
// drops longer ones, until r ends. It never keeps data beyond one line, so a
// helper cannot make the reader grow.
func eachLine(r io.Reader, fn func(line string)) {
	br := bufio.NewReaderSize(r, maxLineBytes)
	var buf []byte
	skipping := false
	for {
		chunk, isPrefix, err := br.ReadLine()
		if err != nil {
			return
		}
		if skipping || len(buf)+len(chunk) > maxLineBytes {
			skipping = isPrefix
			buf = buf[:0]
			continue
		}
		buf = append(buf, chunk...)
		if isPrefix {
			continue
		}
		// Reading goes on after a failed line, so the helper never blocks.
		recovery.Run(nil, "pii.ner_helper_output", func() { fn(string(buf)) })
		buf = buf[:0]
	}
}

// scanReady reads the helper's standard output and reports the model SHA from
// the ready line. Every other line is dropped.
func scanReady(r io.Reader, ready chan<- string) {
	sent := false
	eachLine(r, func(line string) {
		if sent {
			return
		}
		if m := readyLineRe.FindStringSubmatch(line); m != nil {
			ready <- m[1]
			sent = true
		}
	})
}

// stderrCodes maps fixed fragments of known helper errors to codes. All but
// inference_stuck end a helper during its start; that one ends a running
// helper whose model hangs, and the supervisor restarts it. The helper's error
// lines are never logged themselves.
var stderrCodes = []struct{ fragment, code string }{
	{"inference_stuck", "inference_stuck"},
	{"stuck timeout", "stuck_timeout_invalid"},
	{"another helper already holds", "socket_locked"},
	{"socket directory", "socket_dir_invalid"},
	{"quantized model cannot run on a gpu", "gpu_model_quantized"},
	{"start onnx runtime with cuda", "gpu_unavailable"},
	{"gpu warm-up", "gpu_warmup_failed"},
	{"several .onnx files", "onnx_ambiguous"},
	{"no .onnx file found", "onnx_missing"},
	{"not found in model directory", "onnx_missing"},
	{"start onnx runtime", "ort_unavailable"},
	{"load token classification model", "model_load_failed"},
	{"load gliner model", "model_load_failed"},
	{"model hash does not match", "model_hash_mismatch"},
	{"expected model hash", "model_hash_mismatch"},
	{"open model", "model_open_failed"},
	{"token", "token_invalid"},
}

// scanStderr drains the helper's standard error without keeping or logging
// any line. It records the code of the first final error line that matches a
// known startup error.
func scanStderr(r io.Reader, code *atomic.Value) {
	eachLine(r, func(line string) {
		if code.Load() != nil || !strings.Contains(line, "voidllm-ner failed") {
			return
		}
		for _, c := range stderrCodes {
			if strings.Contains(line, c.fragment) {
				code.Store(c.code)
				return
			}
		}
	})
}

// prepareSocketDir creates dir with mode 0700 when missing and checks that it
// is a directory owned by the current user that group and others cannot
// enter. It returns the absolute path.
func prepareSocketDir(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("ner socket directory is not set")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve ner socket directory: %w", err)
	}
	if len(abs) > maxSocketDirLen {
		return "", fmt.Errorf("ner socket directory path is longer than %d bytes", maxSocketDirLen)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return "", fmt.Errorf("create ner socket directory: %w", err)
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return "", fmt.Errorf("stat ner socket directory: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("ner socket directory is not a directory")
	}
	if !ownedByUs(info) {
		return "", errors.New("ner socket directory must be owned by the user running voidllm")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("ner socket directory must not be accessible by group or others (mode 0700)")
	}
	return abs, nil
}

// writeTokenFile creates path exclusively with mode 0600 and writes a fresh
// random bearer token into it. It returns the token.
func writeTokenFile(path string) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate helper token: %w", err)
	}
	token := hex.EncodeToString(raw[:])
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("create helper token file: %w", err)
	}
	if _, err := f.WriteString(token + "\n"); err != nil {
		return "", errors.Join(fmt.Errorf("write helper token file: %w", err), f.Close())
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close helper token file: %w", err)
	}
	return token, nil
}

// SocketDirFits reports whether a socket path inside dir stays below the
// length limit of Unix socket addresses.
func SocketDirFits(dir string) bool {
	abs, err := filepath.Abs(dir)
	return err == nil && len(abs) <= maxSocketDirLen
}

// IsPrivateDir reports whether path is an existing directory owned by the
// current user that group and others cannot enter. VoidLLM uses it to decide
// whether a runtime directory is fit to hold the helper socket.
func IsPrivateDir(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	return ownedByUs(info) && info.Mode().Perm()&0o077 == 0
}
