// Command voidllm-ner is a PII entity detection helper. It loads one ONNX
// NER model and serves the /v1/detect contract. It sees request text in
// plaintext and belongs in the same trust zone as the proxy; it never logs or
// stores that text.
//
// Without a subcommand it is the helper VoidLLM starts itself: it serves a
// private Unix socket, lives only as long as its parent, needs no license and
// makes no network connection. With "-device cuda" it runs the model on an
// NVIDIA GPU, or ends with an error; it never falls back to the CPU.
//
// However it is run, it ends itself when one run of its model takes longer
// than -stuck-timeout: a native call that hangs cannot be interrupted, and
// whoever started the helper starts it again.
//
// "serve" runs it as a service of its own, which needs an Enterprise license.
// "healthcheck" asks a running service whether it is alive and "version"
// prints the release.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/voidmind-io/voidllm/ner/internal/harden"
	"github.com/voidmind-io/voidllm/ner/internal/model"
	"github.com/voidmind-io/voidllm/ner/internal/server"
)

// defaultORTDir is the directory the helper searches for libonnxruntime.so
// when -ort-dir is not given. Image builds replace it at link time with
// -ldflags "-X main.defaultORTDir=<dir>".
var defaultORTDir = "/usr/lib"

// version is the release of the helper, set at link time with
// -ldflags "-X main.version=<version>".
var version = "dev"

// tokenEnv names the environment variable that can carry the bearer token.
const tokenEnv = "VOIDLLM_NER_TOKEN"

// parentPollInterval is how often the helper checks that its parent lives.
const parentPollInterval = 2 * time.Second

// stuckTimeoutEnv names the environment variable of the -stuck-timeout flag.
const stuckTimeoutEnv = "VOIDLLM_NER_STUCK_TIMEOUT"

// stuckCode is the fixed code of a helper that ends itself because one run of
// the model takes too long. VoidLLM looks for it in the error line.
const stuckCode = "inference_stuck"

// stuckNotPositive refuses a limit of zero or less. VoidLLM looks for "stuck
// timeout" in the error line.
const stuckNotPositive = "stuck timeout must be positive"

// defaultStuckTimeout is the longest one run of the model may take unless
// -stuck-timeout says otherwise. It is several times the longest normal run:
// one batch of the accurate model on a busy CPU with one thread per session
// takes up to about half a minute.
const defaultStuckTimeout = 3 * time.Minute

// stuckLogTimeout bounds how long ending a stuck helper waits for its log
// line to be written.
const stuckLogTimeout = time.Second

// shutdownTimeout bounds the wait for running requests at shutdown.
const shutdownTimeout = 10 * time.Second

const (
	defaultChunkTokens     = 400
	defaultOverlapTokens   = 64
	defaultGLiNERThreshold = 0.05
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	// First of all, before any thread of a C library reads the environment. The
	// helper does not start when this fails.
	if err := model.DisableRuntimeTelemetry(); err != nil {
		log.LogAttrs(context.Background(), slog.LevelError, "voidllm-ner failed", slog.String("error", err.Error()))
		os.Exit(1)
	}
	if err := dispatch(os.Args[1:], os.Stdout, log); err != nil {
		log.LogAttrs(context.Background(), slog.LevelError, "voidllm-ner failed", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

// dispatch runs the subcommand of args. Anything else is the invocation by
// VoidLLM, which has flags only.
func dispatch(args []string, stdout io.Writer, log *slog.Logger) error {
	if len(args) == 0 {
		return run(args, stdout, log)
	}
	switch args[0] {
	case "serve":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		return serve(ctx, args[1:], productionDeps(), log)
	case "healthcheck":
		return runHealthcheck(args[1:], os.Getenv)
	case "version":
		if len(args) > 1 {
			return errors.New("version takes no arguments")
		}
		if _, err := fmt.Fprintln(stdout, version); err != nil {
			return fmt.Errorf("write version: %w", err)
		}
		return nil
	}
	return run(args, stdout, log)
}

type options struct {
	socket, workdir, tokenFile string
	cfg                        model.Config
	kind                       string
	maxTexts, maxTotalBytes    int
	maxInflight                int
	// parentPID is the process id of the supervisor that started the helper; 0
	// means the parent at start is taken as the expected one.
	parentPID int
	timeout   time.Duration
	// checkRuntime loads the ONNX Runtime library without a model and exits.
	// With -device cuda it also checks that the GPU can be used.
	checkRuntime bool
}

func parseFlags(args []string) (options, error) {
	var o options
	cpus := runtime.NumCPU()
	defWorkers, defThreads := model.DefaultParallelism(cpus)
	fs := flag.NewFlagSet("voidllm-ner", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.socket, "socket", "", "absolute path of the Unix socket (required); its directory must be mode 0700")
	fs.StringVar(&o.workdir, "workdir", "/", "working directory the process changes into at start")
	fs.StringVar(&o.tokenFile, "token-file", "", "file holding the bearer token (alternative to "+tokenEnv+")")
	fs.StringVar(&o.cfg.Dir, "model-dir", "", "model directory with config.json, tokenizer.json and the ONNX file (required)")
	fs.StringVar(&o.cfg.ONNX, "onnx", "", "ONNX file relative to the model directory (default: the only .onnx file)")
	fs.StringVar(&o.cfg.Name, "model-name", "", "model name in the model id (default: model directory name)")
	fs.StringVar(&o.cfg.ExpectSHA256, "expect-model-sha", "", "model hash (the sha256 in the ready line) the loaded files must have; the helper refuses to start on a mismatch")
	fs.StringVar(&o.kind, "kind", string(model.KindTokCls), "model kind: tokcls or gliner")
	fs.StringVar(&o.cfg.ORTDir, "ort-dir", defaultORTDir, "directory holding libonnxruntime.so")
	fs.BoolVar(&o.checkRuntime, "check-runtime", false, "load the ONNX Runtime library without a model, print ok and exit")
	deviceFlags(fs, &o.cfg)
	fs.IntVar(&o.cfg.Workers, "workers", defWorkers, "parallel inference sessions")
	fs.IntVar(&o.cfg.Threads, "threads", defThreads, "intra-op threads per session")
	fs.IntVar(&o.cfg.ChunkTokens, "chunk-tokens", defaultChunkTokens, "token budget per window (tokcls)")
	fs.IntVar(&o.cfg.OverlapTokens, "overlap-tokens", defaultOverlapTokens, "token overlap between windows (tokcls)")
	fs.Float64Var(&o.cfg.GLiNERThreshold, "gliner-threshold", defaultGLiNERThreshold, "GLiNER decode floor; requests cannot see spans below it")
	fs.IntVar(&o.maxTexts, "max-texts", server.DefaultMaxTexts, "maximum texts per request")
	fs.IntVar(&o.maxTotalBytes, "max-total-bytes", server.DefaultMaxTotalBytes, "maximum summed text bytes per request")
	fs.IntVar(&o.maxInflight, "max-inflight", 0, "maximum admitted detect requests (default: 4 per worker, 16 with -device cuda)")
	fs.IntVar(&o.parentPID, "parent-pid", 0, "expected parent process id; the helper exits at once when its parent differs (default: the parent at start)")
	fs.DurationVar(&o.timeout, "timeout", server.DefaultTimeout, "per-request deadline including queueing")
	stuckFlag(fs, &o.cfg)
	if err := fs.Parse(args); err != nil {
		return o, fmt.Errorf("flags: %w", err)
	}
	if fs.NArg() > 0 {
		return o, errors.New("unexpected arguments")
	}
	set := setFlags(fs)
	if err := model.ValidateDevice(o.cfg.Device, o.cfg.GPUID, set["gpu-id"]); err != nil {
		return o, err
	}
	if !filepath.IsAbs(o.workdir) {
		return o, errors.New("-workdir must be absolute")
	}
	// A flag the operator gave is checked whatever the run is for; the default
	// is positive.
	if o.cfg.StuckTimeout <= 0 {
		return o, errors.New(stuckNotPositive)
	}
	if o.checkRuntime {
		return o, nil
	}
	// The helper VoidLLM starts takes this one setting from the environment
	// too: VoidLLM passes no flag for it. It is read after the runtime check,
	// which runs no model: a wrong value must not pass for an unusable GPU.
	if v := os.Getenv(stuckTimeoutEnv); v != "" && !set["stuck-timeout"] {
		if err := fs.Set("stuck-timeout", v); err != nil {
			return o, fmt.Errorf("stuck timeout: environment variable %s: %w", stuckTimeoutEnv, err)
		}
	}
	if o.cfg.StuckTimeout <= 0 {
		return o, errors.New(stuckNotPositive)
	}
	if o.socket == "" || o.cfg.Dir == "" {
		return o, errors.New("-socket and -model-dir are required")
	}
	o.cfg.Kind = model.Kind(o.kind)
	if o.cfg.Kind == model.KindTokCls {
		if err := model.ValidateChunking(o.cfg.ChunkTokens, o.cfg.OverlapTokens); err != nil {
			return o, err
		}
	}
	applyDeviceDefaults(&o.cfg, set, cpus, &o.maxInflight)
	return o, nil
}

func run(args []string, stdout io.Writer, log *slog.Logger) error {
	o, err := parseFlags(args)
	if err != nil {
		return err
	}
	if o.checkRuntime {
		// The same directory as a normal start, so that a relative -ort-dir
		// means the same in both.
		if err := os.Chdir(o.workdir); err != nil {
			return fmt.Errorf("change working directory: %w", err)
		}
		if err := model.CheckRuntime(context.Background(), o.cfg.ORTDir, o.cfg.Device, o.cfg.GPUID); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(stdout, "ok"); err != nil {
			return fmt.Errorf("write result: %w", err)
		}
		return nil
	}
	// The helper creates its socket and lock file, and both must be private
	// (the socket is checked for mode 0600 in Listen). The umask is process
	// wide, so it is set before the helper starts any goroutine of its own. On
	// a GPU the CUDA driver also creates directories for its kernel cache,
	// which need the search bit: the umask is 0177 only around Listen there.
	umask := helperUmask(o.cfg.Device)
	syscall.Umask(umask)
	if err := harden.DisableCoreDumps(); err != nil {
		return err
	}
	if err := os.Chdir(o.workdir); err != nil {
		return fmt.Errorf("change working directory: %w", err)
	}
	token, err := server.LoadToken(tokenEnv, o.tokenFile)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// Without a parent death signal (every Unix but Linux) a helper whose
	// parent died would keep running with the model in memory: shut down when
	// the parent id changes.
	ctx, cancelParent := context.WithCancel(ctx)
	defer cancelParent()
	stopWatch := harden.WatchParent(expectedParent(o.parentPID), parentPollInterval, os.Getppid, cancelParent)
	defer stopWatch()

	start := time.Now()
	o.cfg.OnStuck = endStuck(log, os.Exit)
	loaded, err := model.Open(ctx, o.cfg)
	if err != nil {
		return fmt.Errorf("open model: %w", err)
	}
	srv, err := server.New(server.Config{
		Detector:      loaded.Detector,
		ModelID:       loaded.ID,
		ModelSHA256:   loaded.SHA256,
		Labels:        loaded.Labels,
		Device:        o.cfg.Device.Name(),
		Token:         token,
		MaxTexts:      o.maxTexts,
		MaxTotalBytes: o.maxTotalBytes,
		Timeout:       o.timeout,
		MaxInflight:   o.maxInflight,
		Logger:        log,
	})
	if err != nil {
		return errors.Join(err, loaded.Detector.Close())
	}
	syscall.Umask(socketUmask)
	sock, err := server.Listen(o.socket)
	syscall.Umask(umask)
	if err != nil {
		return errors.Join(err, loaded.Detector.Close())
	}
	log.LogAttrs(ctx, slog.LevelInfo, "voidllm-ner ready",
		slog.String("model", loaded.ID),
		slog.String("device", o.cfg.Device.Name()),
		slog.Int("workers", o.cfg.Workers),
		slog.Int("threads", o.cfg.Threads),
		slog.Int64("startup_ms", time.Since(start).Milliseconds()),
	)
	if _, err := fmt.Fprintf(stdout, "ready %s\n", loaded.SHA256); err != nil {
		return errors.Join(fmt.Errorf("write ready line: %w", err), sock.Close(), loaded.Detector.Close())
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(sock.Listener) }()
	var runErr error
	served := false
	select {
	case runErr = <-serveErr:
		served = true
	case <-ctx.Done():
	}
	// Whatever ended the server, cancel and drain the handlers before the
	// model is closed.
	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	runErr = errors.Join(runErr, srv.Shutdown(sctx))
	cancel()
	if !served {
		runErr = errors.Join(runErr, <-serveErr)
	}
	runErr = errors.Join(runErr, sock.Close())
	if errors.Is(runErr, server.ErrHandlersRunning) {
		// A handler may still use the model; closing it now could crash the
		// process. Exit instead and let the OS reclaim everything.
		return runErr
	}
	return errors.Join(runErr, loaded.Detector.Close())
}

// socketUmask makes the socket mode 0600.
const socketUmask = 0o177

// helperUmask returns the umask of the helper outside of Listen. Both keep
// every file private to the user.
func helperUmask(device model.Device) int {
	if device == model.DeviceCUDA {
		return 0o077
	}
	return socketUmask
}

// expectedParent returns the parent process id the helper must keep: the one
// the supervisor passed, or the parent at start.
func expectedParent(flagPID int) int {
	if flagPID > 0 {
		return flagPID
	}
	return os.Getppid()
}

// stuckFlag defines the flag that limits one run of the model.
func stuckFlag(fs *flag.FlagSet, cfg *model.Config) {
	fs.DurationVar(&cfg.StuckTimeout, "stuck-timeout", defaultStuckTimeout,
		"longest one run of the model (one batch) may take before the helper ends itself")
}

// endStuck returns what ends the process when a run of the model takes too
// long. A native call cannot be interrupted, so there is no orderly shutdown,
// which would wait for it: the line is logged and exit ends every thread. A
// log that nobody reads blocks its writer, so the line gets stuckLogTimeout
// and the process ends either way.
func endStuck(log *slog.Logger, exit func(int)) func(run, limit time.Duration) {
	return func(run, limit time.Duration) {
		written := make(chan struct{})
		go func() {
			defer close(written)
			log.LogAttrs(context.Background(), slog.LevelError, "voidllm-ner failed",
				slog.String("error", stuckCode),
				slog.Int64("run_ms", run.Milliseconds()),
				slog.Int64("limit_ms", limit.Milliseconds()),
			)
		}()
		select {
		case <-written:
		case <-time.After(stuckLogTimeout):
		}
		exit(1)
	}
}

// deviceFlags defines the flags that say where the model runs.
func deviceFlags(fs *flag.FlagSet, cfg *model.Config) {
	cfg.Device = model.DeviceCPU
	fs.Func("device", "cpu or cuda (NVIDIA GPU, never a fallback to the CPU) (default: cpu)", func(v string) error {
		cfg.Device = model.Device(v)
		return nil
	})
	fs.IntVar(&cfg.GPUID, "gpu-id", 0, "number of the GPU, only with -device cuda")
}

// setFlags returns the names of the flags that were given a value.
func setFlags(fs *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

// applyDeviceDefaults sizes the helper for its device, after all flags are
// parsed: on a GPU it replaces the workers and threads the operator did not
// set. maxInflight 0 means the default of the device.
func applyDeviceDefaults(cfg *model.Config, set map[string]bool, cpus int, maxInflight *int) {
	gpu := cfg.Device == model.DeviceCUDA
	if gpu && !set["workers"] {
		cfg.Workers = model.GPUWorkers
	}
	if gpu && !set["threads"] {
		cfg.Threads = model.GPUThreads(cpus)
	}
	switch {
	case *maxInflight != 0:
	case gpu:
		*maxInflight = model.GPUInflight
	default:
		*maxInflight = 4 * cfg.Workers
	}
}
