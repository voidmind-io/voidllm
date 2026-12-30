// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/internal/recovery"
	"github.com/voidmind-io/voidllm/internal/transporterr"
	"github.com/voidmind-io/voidllm/ner/internal/harden"
	"github.com/voidmind-io/voidllm/ner/internal/licensing"
	"github.com/voidmind-io/voidllm/ner/internal/model"
	"github.com/voidmind-io/voidllm/ner/internal/secretfile"
	"github.com/voidmind-io/voidllm/ner/internal/server"
	"github.com/voidmind-io/voidllm/ner/internal/state"
)

const (
	// envPrefix starts the environment variable of every serve flag.
	envPrefix = "VOIDLLM_NER_"
	// licenseEnv can carry the license key.
	licenseEnv = "VOIDLLM_LICENSE"
	// defaultDataDir holds the state and the downloaded models.
	defaultDataDir = "/data"
	// minServeTokenLength is the shortest token serve mode accepts.
	minServeTokenLength = 32
	// maxLicenseBytes is the largest accepted license file.
	maxLicenseBytes = 16 << 10
	// modelsDirName is the model cache below the data directory.
	modelsDirName = "models"

	// loadDrainTimeout bounds the wait for the model loader at shutdown.
	loadDrainTimeout = 10 * time.Second
	maxModelBackoff  = 5 * time.Minute
	// modelAlarmAfter is how long a download may fail before it is logged as
	// an error and not only as a warning.
	modelAlarmAfter = 30 * time.Minute
)

type serveOptions struct {
	socket, listen, tlsCert, tlsKey string
	tokenFile, licenseFile, dataDir string
	modelID, modelDir, registry     string
	cfg                             model.Config
	kind                            string
	maxTexts, maxTotalBytes         int
	maxInflight                     int
	timeout                         time.Duration
}

// serveDeps are the parts of serve mode that tests replace.
type serveDeps struct {
	lookupEnv func(string) string
	open      func(context.Context, model.Config) (*model.Loaded, error)
	// check proves that the runtime can use the device, see
	// model.CheckRuntime.
	check   func(ctx context.Context, ortDir string, device model.Device, gpuID int) error
	resolve func(context.Context, modelstore.Model, modelstore.FetchOptions) (modelstore.ResolvedModel, error)
	// license carries the server URL and delays; the other fields are set by
	// serve.
	license licensing.Config
	// onListen, when set, receives the address once requests are accepted.
	onListen func(net.Addr)
	// modelBackoff is the wait before the second attempt to fetch a model.
	modelBackoff time.Duration
	// modelAlarm and loadDrain stand for modelAlarmAfter and
	// loadDrainTimeout.
	modelAlarm, loadDrain time.Duration
}

func productionDeps() serveDeps {
	return serveDeps{
		lookupEnv:    os.Getenv,
		open:         model.Open,
		check:        model.CheckRuntime,
		resolve:      modelstore.Resolve,
		modelBackoff: 5 * time.Second,
		modelAlarm:   modelAlarmAfter,
		loadDrain:    loadDrainTimeout,
	}
}

// parseWithEnv parses args and then gives every flag that was not set the
// value of its environment variable: VOIDLLM_NER_ and the flag name in upper
// case with underscores. An empty variable counts as unset.
func parseWithEnv(fs *flag.FlagSet, args []string, lookup func(string) string) error {
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("flags: %w", err)
	}
	if fs.NArg() > 0 {
		return errors.New("unexpected arguments")
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	var err error
	fs.VisitAll(func(f *flag.Flag) {
		env := envPrefix + strings.ToUpper(strings.ReplaceAll(f.Name, "-", "_"))
		v := lookup(env)
		if err != nil || set[f.Name] || v == "" {
			return
		}
		if serr := fs.Set(f.Name, v); serr != nil {
			err = fmt.Errorf("environment variable %s: %w", env, serr)
		}
	})
	return err
}

func parseServeFlags(args []string, lookup func(string) string) (serveOptions, error) {
	var o serveOptions
	// GOMAXPROCS follows the CPU limit of a container.
	cpus := runtime.GOMAXPROCS(0)
	defWorkers, defThreads := model.DefaultParallelism(cpus)
	fs := flag.NewFlagSet("voidllm-ner serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.socket, "socket", "", "absolute path of the Unix socket; its directory must be mode 0700")
	fs.StringVar(&o.listen, "listen", "", "TCP address host:port (alternative to -socket)")
	fs.StringVar(&o.tlsCert, "tls-cert", "", "PEM certificate file; required unless -listen is a loopback address")
	fs.StringVar(&o.tlsKey, "tls-key", "", "PEM key file of the certificate")
	fs.StringVar(&o.tokenFile, "token-file", "", "file holding the bearer token (alternative to "+tokenEnv+")")
	fs.StringVar(&o.licenseFile, "license-file", "", "file holding the license key, read again while running (alternative to "+licenseEnv+", which needs a restart to change)")
	fs.StringVar(&o.dataDir, "data-dir", defaultDataDir, "directory for state and downloaded models; it must belong to this helper alone")
	fs.StringVar(&o.modelID, "model", "", "catalog model id (default: "+modelstore.DefaultModelID+")")
	fs.StringVar(&o.registry, "registry", "", "registry host that mirrors the catalog models")
	fs.StringVar(&o.modelDir, "model-dir", "", "local model directory (alternative to -model)")
	fs.StringVar(&o.cfg.ONNX, "onnx", "", "ONNX file relative to -model-dir")
	fs.StringVar(&o.kind, "kind", "", "model kind of -model-dir: tokcls (default) or gliner")
	fs.StringVar(&o.cfg.Name, "model-name", "", "model name in the model id")
	fs.StringVar(&o.cfg.ExpectSHA256, "expect-model-sha", "", "model hash the files of -model-dir must have")
	fs.StringVar(&o.cfg.ORTDir, "ort-dir", defaultORTDir, "directory holding libonnxruntime.so")
	fs.IntVar(&o.cfg.Workers, "workers", defWorkers, "parallel inference sessions")
	fs.IntVar(&o.cfg.Threads, "threads", defThreads, "intra-op threads per session")
	fs.IntVar(&o.cfg.ChunkTokens, "chunk-tokens", defaultChunkTokens, "token budget per window (tokcls)")
	fs.IntVar(&o.cfg.OverlapTokens, "overlap-tokens", defaultOverlapTokens, "token overlap between windows (tokcls)")
	fs.Float64Var(&o.cfg.GLiNERThreshold, "gliner-threshold", defaultGLiNERThreshold, "GLiNER decode floor")
	fs.IntVar(&o.maxTexts, "max-texts", server.DefaultMaxTexts, "maximum texts per request")
	fs.IntVar(&o.maxTotalBytes, "max-total-bytes", server.DefaultMaxTotalBytes, "maximum summed text bytes per request")
	fs.IntVar(&o.maxInflight, "max-inflight", 0, "maximum admitted detect requests (default: 4 per worker, 16 with -device cuda)")
	fs.DurationVar(&o.timeout, "timeout", server.DefaultTimeout, "per-request deadline including queueing")
	deviceFlags(fs, &o.cfg)
	stuckFlag(fs, &o.cfg)
	if err := parseWithEnv(fs, args, lookup); err != nil {
		return o, err
	}
	set := setFlags(fs)
	if o.cfg.StuckTimeout <= 0 {
		return o, errors.New(stuckNotPositive)
	}
	if err := model.ValidateDevice(o.cfg.Device, o.cfg.GPUID, set["gpu-id"]); err != nil {
		return o, err
	}

	switch {
	case (o.socket == "") == (o.listen == ""):
		return o, errors.New("set exactly one of -socket and -listen")
	case o.socket != "" && (o.tlsCert != "" || o.tlsKey != ""):
		return o, errors.New("-tls-cert and -tls-key belong to -listen")
	case (o.tlsCert == "") != (o.tlsKey == ""):
		return o, errors.New("-tls-cert and -tls-key must be set together")
	}
	if o.listen != "" {
		if err := server.CheckTCPAddress(o.listen, o.tlsCert != ""); err != nil {
			return o, err
		}
	}
	if o.dataDir == "" || !filepath.IsAbs(o.dataDir) {
		return o, errors.New("-data-dir must be absolute")
	}
	if o.modelDir != "" {
		if o.modelID != "" || o.registry != "" {
			return o, errors.New("-model-dir cannot be combined with -model or -registry")
		}
		if o.kind == "" {
			o.kind = string(model.KindTokCls)
		}
	} else {
		if o.cfg.ONNX != "" || o.kind != "" || o.cfg.ExpectSHA256 != "" {
			return o, errors.New("-onnx, -kind and -expect-model-sha belong to -model-dir, the catalog sets them")
		}
		// The catalog hash covers these settings.
		if o.cfg.ChunkTokens != defaultChunkTokens || o.cfg.OverlapTokens != defaultOverlapTokens || o.cfg.GLiNERThreshold != defaultGLiNERThreshold {
			return o, errors.New("-chunk-tokens, -overlap-tokens and -gliner-threshold cannot change for a catalog model")
		}
		if o.modelID == "" {
			o.modelID = modelstore.DefaultModelID
		}
		if o.registry != "" && !modelstore.ValidRegistry(o.registry) {
			return o, errors.New("-registry must be a host with an optional port")
		}
	}
	o.cfg.Kind = model.Kind(o.kind)
	if o.cfg.Kind == model.KindTokCls {
		if err := model.ValidateChunking(o.cfg.ChunkTokens, o.cfg.OverlapTokens); err != nil {
			return o, err
		}
	}
	applyDeviceDefaults(&o.cfg, set, cpus, &o.maxInflight)
	if o.cfg.Workers < 1 || o.cfg.Threads < 1 {
		return o, errors.New("-workers and -threads must be at least 1")
	}
	return o, nil
}

// readSecret returns a secret from the environment variable env or from file,
// or an empty string when neither is set. The variable is removed from the
// process environment.
func readSecret(lookup func(string) string, env, file string, limit int64) (string, error) {
	value := lookup(env)
	if value != "" && file != "" {
		return "", fmt.Errorf("set either %s or the file, not both", env)
	}
	if file != "" {
		data, err := secretfile.Read(file, limit, secretfile.OwnerRootOrSelf)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(data)), nil
	}
	if err := os.Unsetenv(env); err != nil {
		return "", fmt.Errorf("unset %s: %w", env, err)
	}
	return strings.TrimSpace(value), nil
}

func readToken(lookup func(string) string, file string) ([]byte, error) {
	token, err := readSecret(lookup, tokenEnv, file, server.MaxTokenFileSize)
	if err != nil {
		return nil, fmt.Errorf("token: %w", err)
	}
	if len(token) < minServeTokenLength {
		return nil, fmt.Errorf("a bearer token of at least %d characters is required: set %s or -token-file", minServeTokenLength, tokenEnv)
	}
	return []byte(token), nil
}

// readLicense returns the configured license key. A license file that does not
// exist yet, for example an optional secret, is not an error: it is read again
// while the helper runs.
func readLicense(lookup func(string) string, file string, log *slog.Logger) (string, error) {
	key, err := readSecret(lookup, licenseEnv, file, maxLicenseBytes)
	if file != "" && errors.Is(err, fs.ErrNotExist) {
		log.LogAttrs(context.Background(), slog.LevelWarn, "license file does not exist yet", slog.String("file", file))
		return "", nil
	}
	return key, err
}

// licenseReloader returns what reads the license file again, or nil without a
// file.
func licenseReloader(file string) func() (string, error) {
	if file == "" {
		return nil
	}
	return func() (string, error) {
		data, err := secretfile.Read(file, maxLicenseBytes, secretfile.OwnerRootOrSelf)
		return strings.TrimSpace(string(data)), err
	}
}

// serve runs the helper as a service of its own until ctx ends.
func serve(ctx context.Context, args []string, deps serveDeps, log *slog.Logger) (err error) {
	o, err := parseServeFlags(args, deps.lookupEnv)
	if err != nil {
		return err
	}
	var catalog modelstore.Model
	if o.modelDir == "" {
		if catalog, err = modelstore.LookupModel(o.modelID); err != nil {
			return err
		}
		if o.cfg.Device == model.DeviceCUDA && catalog.Quantized {
			return fmt.Errorf("%w: %s is quantized; set -model %s", model.ErrQuantized, catalog.ID, modelstore.GPUModelID)
		}
	}
	// Until the socket is bound the umask makes it mode 0600, see run.
	syscall.Umask(0o177)
	if err := harden.DisableCoreDumps(); err != nil {
		return err
	}
	token, err := readToken(deps.lookupEnv, o.tokenFile)
	if err != nil {
		return err
	}
	key, err := readLicense(deps.lookupEnv, o.licenseFile, log)
	if err != nil {
		return fmt.Errorf("license: %w", err)
	}

	ln, closeListener, err := listen(o, log)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeListener()) }()
	// Downloads and state files need the search bit on directories.
	syscall.Umask(0o077)

	store := state.Open(ctx, o.dataDir, log)
	defer func() { err = errors.Join(err, store.Close()) }()
	// Stopped while waiting for the state of the helper this one replaces:
	// nothing is started, so nothing is written.
	if ctx.Err() != nil {
		return nil
	}

	lcfg := deps.license
	lcfg.Key, lcfg.Store, lcfg.Version, lcfg.Log = key, store, version, log
	lcfg.Reload = licenseReloader(o.licenseFile)
	lic, err := licensing.Start(ctx, lcfg)
	if err != nil {
		return err
	}
	defer lic.Close()

	srv, err := server.New(server.Config{
		Deferred:      true,
		Licensed:      lic.Entitled,
		OnInstance:    lic.SetParent,
		Token:         token,
		MaxTexts:      o.maxTexts,
		MaxTotalBytes: o.maxTotalBytes,
		Timeout:       o.timeout,
		MaxInflight:   o.maxInflight,
		Logger:        log,
	})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	log.LogAttrs(ctx, slog.LevelInfo, "voidllm-ner serving",
		slog.String("version", version),
		slog.String("network", ln.Addr().Network()),
		slog.String("address", ln.Addr().String()),
		slog.Bool("tls", o.tlsCert != ""),
	)
	if deps.onListen != nil {
		deps.onListen(ln.Addr())
	}

	// The model loads while the probes are answered. It loads without a
	// license too, so a renewal takes effect at once.
	type loadResult struct {
		loaded *model.Loaded
		err    error
	}
	o.cfg.OnStuck = endStuck(log, os.Exit)
	loading := make(chan loadResult, 1)
	go func() {
		start := time.Now()
		// A load that fails this way ends the helper like any failed load.
		loaded, err := recovery.Value(log, "ner.model_load", func() (*model.Loaded, error) {
			return loadModel(ctx, o, catalog, deps, log)
		})
		if err == nil {
			srv.SetModel(server.Model{Detector: loaded.Detector, ID: loaded.ID, SHA256: loaded.SHA256, Labels: loaded.Labels, Device: o.cfg.Device.Name()})
			log.LogAttrs(ctx, slog.LevelInfo, "model loaded",
				slog.String("model", loaded.ID),
				slog.String("device", o.cfg.Device.Name()),
				slog.Int("workers", o.cfg.Workers),
				slog.Int("threads", o.cfg.Threads),
				slog.Int64("startup_ms", time.Since(start).Milliseconds()),
			)
		}
		loading <- loadResult{loaded, err}
	}()

	var result *loadResult
	var runErr error
	stopped := false
	for !stopped {
		select {
		case serr := <-serveErr:
			runErr, serveErr, stopped = errors.Join(runErr, serr), nil, true
		case r := <-loading:
			result, loading = &r, nil
			if r.err != nil && ctx.Err() == nil {
				runErr = fmt.Errorf("load model: %w", r.err)
				stopped = true
			}
		case <-ctx.Done():
			stopped = true
		}
	}
	cancel()
	sctx, scancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer scancel()
	runErr = errors.Join(runErr, srv.Shutdown(sctx))
	if serveErr != nil {
		runErr = errors.Join(runErr, <-serveErr)
	}
	if result == nil {
		select {
		case r := <-loading:
			result = &r
		case <-time.After(deps.loadDrain):
			// Creating an inference session cannot be interrupted. A stop
			// that was asked for stays a clean one; the process exit
			// reclaims what the load holds.
			log.LogAttrs(context.Background(), slog.LevelWarn, "model load cannot be interrupted, abandoning it")
		}
	}
	if errors.Is(runErr, server.ErrHandlersRunning) || result == nil || result.loaded == nil {
		return runErr
	}
	return errors.Join(runErr, result.loaded.Detector.Close())
}

// listen opens the one listener of serve mode. The returned function closes it,
// also when the server closed it before, and removes what it leaves behind.
func listen(o serveOptions, log *slog.Logger) (net.Listener, func() error, error) {
	if o.socket != "" {
		sock, err := server.Listen(o.socket)
		if err != nil {
			return nil, nil, err
		}
		return sock.Listener, sock.Close, nil
	}
	ln, err := server.ListenTCP(o.listen, o.tlsCert, o.tlsKey, log)
	if err != nil {
		return nil, nil, err
	}
	return ln, func() error {
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("close listener: %w", err)
		}
		return nil
	}, nil
}

// loadModel makes the model directory available and opens it.
func loadModel(ctx context.Context, o serveOptions, catalog modelstore.Model, deps serveDeps, log *slog.Logger) (*model.Loaded, error) {
	cfg := o.cfg
	cfg.StopWhenCanceled = true
	if o.modelDir != "" {
		cfg.Dir = o.modelDir
		return deps.open(ctx, cfg)
	}
	// A GPU that cannot be used ends the helper before the model is
	// downloaded.
	if cfg.Device == model.DeviceCUDA {
		if err := deps.check(ctx, cfg.ORTDir, cfg.Device, cfg.GPUID); err != nil {
			return nil, fmt.Errorf("check gpu: %w", err)
		}
	}
	resolved, err := fetchModel(ctx, o, catalog, deps, log)
	if err != nil {
		return nil, err
	}
	// A stop that arrived during the download must not start the runtime.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg.Dir, cfg.ONNX = resolved.Dir, resolved.ONNXFile
	cfg.Kind, cfg.ExpectSHA256 = model.Kind(resolved.Kind), resolved.ModelSHA256
	if cfg.Name == "" {
		cfg.Name = resolved.ID
	}
	return deps.open(ctx, cfg)
}

// registryReason says why the registry failed. A network error can name the
// configured proxy, so only its category is returned; other errors are the
// fixed texts of the model store.
func registryReason(err error) string {
	var netErr net.Error
	if errors.As(err, &netErr) {
		return transporterr.Category(err)
	}
	return err.Error()
}

// restrictDir gives the directory at path mode 0700, without following a
// symlink that may stand in its place.
func restrictDir(path string) (err error) {
	d, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return fmt.Errorf("open directory: %w", err)
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	if err := d.Chmod(0o700); err != nil {
		return fmt.Errorf("set directory mode: %w", err)
	}
	return nil
}

// fetchModel resolves a catalog model into the data directory. It keeps trying
// while the registry fails; other failures will not go away by waiting.
func fetchModel(ctx context.Context, o serveOptions, catalog modelstore.Model, deps serveDeps, log *slog.Logger) (modelstore.ResolvedModel, error) {
	cacheDir := filepath.Join(o.dataDir, modelsDirName)
	// A volume mounted with a group (Kubernetes fsGroup) makes the directory
	// group writable again at every start. The change fails for a directory
	// that belongs to someone else or is a symlink, which Resolve judges.
	if err := restrictDir(cacheDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.LogAttrs(ctx, slog.LevelDebug, "cannot restrict the model directory", slog.String("error", err.Error()))
	}
	delay := deps.modelBackoff
	start := time.Now()
	for {
		resolved, err := deps.resolve(ctx, catalog, modelstore.FetchOptions{
			CacheDir: cacheDir,
			Registry: o.registry,
			Log:      log,
			// The hash is checked again when the files are loaded.
			SharedParents: true,
		})
		switch {
		case err == nil:
			return resolved, nil
		case errors.Is(err, modelstore.ErrStorage):
			return resolved, fmt.Errorf("cannot store the model in %s: mount a volume there that user %d can write to, or use -model-dir: %w",
				cacheDir, os.Geteuid(), err)
		case !errors.Is(err, modelstore.ErrRegistry) || ctx.Err() != nil:
			return resolved, err
		}
		level, failing := slog.LevelWarn, time.Since(start)
		if failing >= deps.modelAlarm {
			level = slog.LevelError
		}
		log.LogAttrs(ctx, level, "model is not available yet, trying again",
			slog.Duration("failing_for", failing), slog.Duration("delay", delay), slog.String("reason", registryReason(err)))
		select {
		case <-ctx.Done():
			return resolved, ctx.Err()
		case <-time.After(delay):
		}
		delay = min(2*delay, maxModelBackoff)
	}
}
