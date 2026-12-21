package ner

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Media types and annotation keys of the model artifacts.
const (
	mediaTypeManifest = "application/vnd.oci.image.manifest.v1+json"
	mediaTypeConfig   = "application/vnd.voidllm.ner.model.config.v1+json"
	mediaTypeFile     = "application/vnd.voidllm.ner.model.file.v1"
	mediaTypeLicense  = "application/vnd.voidllm.ner.model.license.v1"
	annotationTitle   = "org.opencontainers.image.title"
	noticeFileName    = "NOTICE.txt"
)

// Limits of the download.
const (
	maxManifestBytes = 1 << 20
	maxConfigBytes   = 64 << 10
	maxTokenBytes    = 64 << 10
	maxRedirects     = 5
	stallTimeout     = time.Minute
	staleTempAge     = 24 * time.Hour
	tempDirPrefix    = ".tmp-"
	defaultAttempts  = 4
	defaultBackoff   = time.Second
)

var (
	// ErrIntegrity reports content that does not match the pinned digest, a
	// blob digest, or the hash or size of the catalog. It is never retried.
	ErrIntegrity = errors.New("ner model integrity check failed")
	// ErrRegistry reports a registry that cannot be reached or answers in an
	// unexpected way.
	ErrRegistry = errors.New("ner model registry error")
	// ErrStorage reports a local file system error.
	ErrStorage = errors.New("ner model storage error")

	challengeParamRe = regexp.MustCompile(`([a-zA-Z_]+)="([^"]*)"`)
)

// FetchOptions configures Resolve.
type FetchOptions struct {
	// CacheDir is the directory that holds the verified models. It is created
	// with mode 0700 when missing. Required.
	CacheDir string
	// Registry replaces the host of the model reference, for a mirror. The
	// repository path and the pinned digest stay the same. Empty keeps the
	// host of the catalog.
	Registry string
	// Client is the HTTP client. Nil uses a client that honors HTTPS_PROXY
	// and NO_PROXY.
	Client *http.Client
	// Log receives progress at info level and retries at warn level. Nil
	// discards.
	Log *slog.Logger
	// Attempts is the number of tries per registry operation. Default 4.
	Attempts int
	// Backoff is the delay before the second try; it doubles after each
	// failure. Default 1s.
	Backoff time.Duration
	// MaxFileBytes lowers the per file size limit below MaxFileBytes. Zero
	// keeps the default.
	MaxFileBytes int64
}

// ResolvedModel is a verified model directory ready for the helper.
type ResolvedModel struct {
	// ID is the catalog id.
	ID string
	// Digest is the pinned manifest digest.
	Digest string
	// Dir is the model directory.
	Dir string
	// ONNXFile is the ONNX file relative to Dir.
	ONNXFile string
	// Kind is the helper model kind.
	Kind string
	// Downloaded reports whether this call fetched the model; false means a
	// verified copy was already in the cache.
	Downloaded bool
}

// NewHTTPClient returns the HTTP client used to reach a model registry. It
// honors HTTPS_PROXY and NO_PROXY like the other outbound clients, speaks
// HTTPS only (also across redirects) and never forwards credentials to
// another host.
func NewHTTPClient() *http.Client { return newHTTPClient(nil) }

// newHTTPClient builds the client; tlsCfg is nil outside of tests.
func newHTTPClient(tlsCfg *tls.Config) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
			TLSClientConfig:       tlsCfg,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			IdleConnTimeout:       30 * time.Second,
			ForceAttemptHTTP2:     true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" {
				return errors.New("redirect to a non https url")
			}
			return nil
		},
	}
}

// DefaultCacheDir returns the model cache directory below the user cache
// directory.
func DefaultCacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("find user cache directory (set settings.pii.ner.model_cache_dir): %w", err)
	}
	return filepath.Join(base, "voidllm", "ner-models"), nil
}

// modelDirName returns the cache directory name of a model: the id and the
// manifest digest, with the colon of the digest replaced so the name is valid
// on every file system.
func modelDirName(m Model) string {
	return m.ID + "@" + strings.Replace(m.Digest, ":", "-", 1)
}

// Resolve returns a verified directory for model m. A copy in the cache is
// verified again (every file against the catalog hash and size) and used when
// it is intact; otherwise the model is downloaded by its pinned manifest
// digest, verified, written to a temporary directory inside the cache and
// moved into place with one rename. A model without a pinned digest is not
// downloadable and returns ErrNotPublished.
func Resolve(ctx context.Context, m Model, opts FetchOptions) (ResolvedModel, error) {
	if err := m.validate(); err != nil {
		return ResolvedModel{}, fmt.Errorf("ner model %q: %w", m.ID, err)
	}
	if err := m.CheckPublished(); err != nil {
		return ResolvedModel{}, err
	}
	if opts.CacheDir == "" {
		return ResolvedModel{}, fmt.Errorf("%w: no cache directory", ErrStorage)
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	if err := prepareCacheDir(opts.CacheDir); err != nil {
		return ResolvedModel{}, err
	}
	cleanStaleTemp(opts.CacheDir, opts.Log)

	final := filepath.Join(opts.CacheDir, modelDirName(m))
	res := ResolvedModel{ID: m.ID, Digest: m.Digest, Dir: final, ONNXFile: m.ONNXFile, Kind: m.Kind}

	start := time.Now()
	switch err := verifyDir(final, m); {
	case err == nil:
		opts.Log.LogAttrs(ctx, slog.LevelInfo, "ner model verified from cache",
			slog.String("model", m.ID), slog.String("digest", m.Digest),
			slog.Duration("duration", time.Since(start)))
		return res, nil
	case errors.Is(err, fs.ErrNotExist) && !dirExists(final):
	default:
		opts.Log.LogAttrs(ctx, slog.LevelWarn, "ner model in cache is not intact, fetching it again",
			slog.String("model", m.ID), slog.String("digest", m.Digest))
		if rmErr := os.RemoveAll(final); rmErr != nil {
			return ResolvedModel{}, fmt.Errorf("%w: remove damaged model directory: %w", ErrStorage, rmErr)
		}
	}

	if err := download(ctx, m, final, opts); err != nil {
		return ResolvedModel{}, err
	}
	res.Downloaded = true
	return res, nil
}

// dirExists reports whether path is an existing directory.
func dirExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// prepareCacheDir creates the cache directory with mode 0700 and refuses one
// that others can write to.
func prepareCacheDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("%w: create cache directory: %w", ErrStorage, err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("%w: stat cache directory: %w", ErrStorage, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: cache path is not a directory", ErrStorage)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%w: cache directory must not be writable by group or others", ErrStorage)
	}
	return nil
}

// cleanStaleTemp removes temporary download directories that an earlier
// crashed run left behind.
func cleanStaleTemp(dir string, log *slog.Logger) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), tempDirPrefix) {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < staleTempAge {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			log.LogAttrs(context.Background(), slog.LevelWarn, "remove stale ner download directory failed")
		}
	}
}

// verifyDir checks that dir holds exactly the files of m, each a regular file
// with the catalog size and SHA-256. It reads through an os.Root so that a
// symlink cannot lead out of the directory. It returns an error wrapping
// fs.ErrNotExist when dir itself is missing and ErrIntegrity otherwise.
func verifyDir(dir string, m Model) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return fmt.Errorf("%w: open model directory: %w", ErrIntegrity, err)
	}
	defer func() { _ = root.Close() }()

	want := make(map[string]ModelFile, len(m.Files))
	for _, f := range m.Files {
		want[f.Name] = f
	}
	if err := checkNoExtras(root, want); err != nil {
		return err
	}
	buf := make([]byte, 1<<20)
	for _, f := range m.Files {
		if err := verifyFile(root, f, buf); err != nil {
			return err
		}
	}
	return nil
}

// checkNoExtras rejects any entry of the model directory that the catalog
// does not list: an extra file, a symlink or a directory of another name.
func checkNoExtras(root *os.Root, want map[string]ModelFile) error {
	top, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return fmt.Errorf("%w: read model directory: %w", ErrIntegrity, err)
	}
	for _, e := range top {
		if e.IsDir() {
			sub, err := fs.ReadDir(root.FS(), e.Name())
			if err != nil {
				return fmt.Errorf("%w: read model directory: %w", ErrIntegrity, err)
			}
			for _, s := range sub {
				if _, ok := want[e.Name()+"/"+s.Name()]; !ok || !s.Type().IsRegular() {
					return fmt.Errorf("%w: unexpected entry in model directory", ErrIntegrity)
				}
			}
			continue
		}
		if _, ok := want[e.Name()]; !ok || !e.Type().IsRegular() {
			return fmt.Errorf("%w: unexpected entry in model directory", ErrIntegrity)
		}
	}
	return nil
}

// verifyFile checks one file of a model directory.
func verifyFile(root *os.Root, f ModelFile, buf []byte) error {
	info, err := root.Lstat(f.Name)
	if err != nil {
		return fmt.Errorf("%w: file %q: %w", ErrIntegrity, f.Name, err)
	}
	if !info.Mode().IsRegular() || info.Size() != f.Size {
		return fmt.Errorf("%w: file %q has the wrong type or size", ErrIntegrity, f.Name)
	}
	fh, err := root.Open(f.Name)
	if err != nil {
		return fmt.Errorf("%w: file %q: %w", ErrIntegrity, f.Name, err)
	}
	defer func() { _ = fh.Close() }()
	h := sha256.New()
	n, err := io.CopyBuffer(h, io.LimitReader(fh, f.Size+1), buf)
	if err != nil {
		return fmt.Errorf("%w: read file %q: %w", ErrStorage, f.Name, err)
	}
	if n != f.Size || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return fmt.Errorf("%w: file %q does not match the catalog hash", ErrIntegrity, f.Name)
	}
	return nil
}

// download fetches m into a temporary directory in the cache and renames it
// to final once every file is verified. The temporary directory is removed on
// every failure, so an aborted download leaves no model directory behind.
func download(ctx context.Context, m Model, final string, opts FetchOptions) (err error) {
	host, repo, err := splitRef(m.Ref)
	if err != nil {
		return fmt.Errorf("ner model %q: %w", m.ID, err)
	}
	if opts.Registry != "" {
		if !ValidRegistry(opts.Registry) {
			return fmt.Errorf("%w: invalid registry host", ErrRegistry)
		}
		host = opts.Registry
	}
	if opts.Client == nil {
		opts.Client = NewHTTPClient()
	}
	if opts.Attempts <= 0 {
		opts.Attempts = defaultAttempts
	}
	if opts.Backoff <= 0 {
		opts.Backoff = defaultBackoff
	}
	fileLimit := MaxFileBytes
	if opts.MaxFileBytes > 0 {
		fileLimit = min(fileLimit, opts.MaxFileBytes)
	}
	for _, f := range m.Files {
		if f.Size > fileLimit {
			return fmt.Errorf("%w: file %q exceeds the size limit", ErrIntegrity, f.Name)
		}
	}

	tmp, err := os.MkdirTemp(opts.CacheDir, tempDirPrefix+m.ID+"-")
	if err != nil {
		return fmt.Errorf("%w: create temporary directory: %w", ErrStorage, err)
	}
	defer func() {
		if err != nil {
			if rmErr := os.RemoveAll(tmp); rmErr != nil {
				err = errors.Join(err, fmt.Errorf("%w: remove temporary directory: %w", ErrStorage, rmErr))
			}
		}
	}()

	c := &registryClient{hc: opts.Client, host: host, repo: repo, log: opts.Log, attempts: opts.Attempts, backoff: opts.Backoff}
	start := time.Now()
	opts.Log.LogAttrs(ctx, slog.LevelInfo, "ner model download started",
		slog.String("model", m.ID), slog.String("digest", m.Digest), slog.String("registry", host))

	layers, err := c.loadManifest(ctx, m)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(tmp)
	if err != nil {
		return fmt.Errorf("%w: open temporary directory: %w", ErrStorage, err)
	}
	defer func() { _ = root.Close() }()
	var total int64
	for _, f := range m.Files {
		if err := c.fetchFile(ctx, root, f, layers[f.Name]); err != nil {
			return err
		}
		total += f.Size
	}
	if err := verifyDir(tmp, m); err != nil {
		return err
	}
	if renameErr := os.Rename(tmp, final); renameErr != nil {
		// Another process may have finished the same model first.
		if verifyDir(final, m) == nil {
			return os.RemoveAll(tmp)
		}
		return fmt.Errorf("%w: move model into place: %w", ErrStorage, renameErr)
	}
	opts.Log.LogAttrs(ctx, slog.LevelInfo, "ner model downloaded and verified",
		slog.String("model", m.ID), slog.String("digest", m.Digest),
		slog.Int("files", len(m.Files)), slog.Int64("bytes", total),
		slog.Duration("duration", time.Since(start)))
	return nil
}

// registryClient speaks the read side of the OCI distribution API.
type registryClient struct {
	hc       *http.Client
	host     string
	repo     string
	log      *slog.Logger
	attempts int
	backoff  time.Duration
	token    string
}

// descriptor is an OCI content descriptor.
type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations"`
}

// manifest is the OCI image manifest of a model artifact.
type manifest struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType"`
	Config        descriptor   `json:"config"`
	Layers        []descriptor `json:"layers"`
}

// modelConfig is the metadata blob of a model artifact.
type modelConfig struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// loadManifest fetches the manifest by its pinned digest, verifies it and the
// config blob, and returns the layer of every catalog file by file name.
func (c *registryClient) loadManifest(ctx context.Context, m Model) (map[string]descriptor, error) {
	var body []byte
	err := c.withRetry(ctx, "manifest", func() error {
		resp, err := c.get(ctx, "/manifests/"+m.Digest, mediaTypeManifest)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := readAllLimited(resp.Body, maxManifestBytes)
		if err != nil {
			return err
		}
		body = b
		return nil
	})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	if "sha256:"+hex.EncodeToString(sum[:]) != m.Digest {
		return nil, fmt.Errorf("%w: manifest does not match the pinned digest", ErrIntegrity)
	}
	layers, man, err := matchManifest(m, body)
	if err != nil {
		return nil, err
	}

	var cfgBody []byte
	err = c.withRetry(ctx, "config", func() error {
		resp, err := c.get(ctx, "/blobs/"+man.Config.Digest, "")
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := readAllLimited(resp.Body, maxConfigBytes)
		if err != nil {
			return err
		}
		cfgBody = b
		return nil
	})
	if err != nil {
		return nil, err
	}
	cfgSum := sha256.Sum256(cfgBody)
	if "sha256:"+hex.EncodeToString(cfgSum[:]) != man.Config.Digest || int64(len(cfgBody)) != man.Config.Size {
		return nil, fmt.Errorf("%w: config blob does not match its digest", ErrIntegrity)
	}
	var cfg modelConfig
	if err := json.Unmarshal(cfgBody, &cfg); err != nil || cfg.ID != m.ID || cfg.Kind != m.Kind {
		return nil, fmt.Errorf("%w: config blob does not describe model %q", ErrIntegrity, m.ID)
	}
	return layers, nil
}

// matchManifest parses a manifest and checks it against the catalog: the
// media types, exactly one layer per catalog file (found by its title
// annotation, never used as a path), and for each layer the digest and size
// the catalog expects. It returns the layers by catalog file name.
func matchManifest(m Model, body []byte) (map[string]descriptor, manifest, error) {
	var man manifest
	if err := json.Unmarshal(body, &man); err != nil {
		return nil, manifest{}, fmt.Errorf("%w: manifest is not valid json", ErrIntegrity)
	}
	if man.SchemaVersion != 2 || man.MediaType != mediaTypeManifest {
		return nil, manifest{}, fmt.Errorf("%w: unexpected manifest type", ErrIntegrity)
	}
	if man.Config.MediaType != mediaTypeConfig || !validDigest(man.Config.Digest) ||
		man.Config.Size <= 0 || man.Config.Size > maxConfigBytes {
		return nil, manifest{}, fmt.Errorf("%w: unexpected config descriptor", ErrIntegrity)
	}
	want := make(map[string]ModelFile, len(m.Files))
	for _, f := range m.Files {
		want[f.Name] = f
	}
	if len(man.Layers) != len(want) {
		return nil, manifest{}, fmt.Errorf("%w: manifest has %d layers, catalog has %d files", ErrIntegrity, len(man.Layers), len(want))
	}
	layers := make(map[string]descriptor, len(want))
	for _, l := range man.Layers {
		f, ok := want[l.Annotations[annotationTitle]]
		if !ok {
			return nil, manifest{}, fmt.Errorf("%w: manifest layer is not in the catalog", ErrIntegrity)
		}
		if _, dup := layers[f.Name]; dup {
			return nil, manifest{}, fmt.Errorf("%w: duplicate layer for file %q", ErrIntegrity, f.Name)
		}
		wantType := mediaTypeFile
		if f.Name == noticeFileName {
			wantType = mediaTypeLicense
		}
		if l.MediaType != wantType {
			return nil, manifest{}, fmt.Errorf("%w: layer of file %q has an unexpected media type", ErrIntegrity, f.Name)
		}
		if l.Digest != "sha256:"+f.SHA256 {
			return nil, manifest{}, fmt.Errorf("%w: layer of file %q does not match the catalog hash", ErrIntegrity, f.Name)
		}
		if l.Size != f.Size {
			return nil, manifest{}, fmt.Errorf("%w: layer of file %q does not match the catalog size", ErrIntegrity, f.Name)
		}
		layers[f.Name] = l
	}
	return layers, man, nil
}

// fetchFile downloads the blob of one catalog file into root, verifying size
// and hash while streaming. The file name comes from the catalog.
func (c *registryClient) fetchFile(ctx context.Context, root *os.Root, f ModelFile, layer descriptor) error {
	if dir := filepath.Dir(f.Name); dir != "." {
		if err := root.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w: create directory: %w", ErrStorage, err)
		}
	}
	start := time.Now()
	err := c.withRetry(ctx, f.Name, func() error {
		return c.fetchBlobTo(ctx, root, f, layer.Digest)
	})
	if err != nil {
		return err
	}
	c.log.LogAttrs(ctx, slog.LevelInfo, "ner model file downloaded",
		slog.String("file", f.Name), slog.Int64("bytes", f.Size), slog.Duration("duration", time.Since(start)))
	return nil
}

// fetchBlobTo makes one attempt to stream a blob into a new file.
func (c *registryClient) fetchBlobTo(ctx context.Context, root *os.Root, f ModelFile, digest string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err := c.get(ctx, "/blobs/"+digest, "")
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.ContentLength > f.Size {
		return fmt.Errorf("%w: file %q is larger than the catalog size", ErrIntegrity, f.Name)
	}
	out, err := root.OpenFile(f.Name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("%w: create file: %w", ErrStorage, err)
	}
	h := sha256.New()
	body := newStallReader(resp.Body, cancel, stallTimeout)
	defer body.stop()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(body, f.Size+1))
	if closeErr := out.Close(); copyErr == nil && closeErr != nil {
		return fmt.Errorf("%w: write file: %w", ErrStorage, closeErr)
	}
	switch {
	case copyErr != nil:
		return &retryableError{err: fmt.Errorf("%w: read blob: %w", ErrRegistry, copyErr)}
	case n > f.Size:
		return fmt.Errorf("%w: file %q is larger than the catalog size", ErrIntegrity, f.Name)
	case n < f.Size:
		return &retryableError{err: fmt.Errorf("%w: blob of file %q ended early", ErrRegistry, f.Name)}
	case "sha256:"+hex.EncodeToString(h.Sum(nil)) != digest:
		return fmt.Errorf("%w: blob of file %q does not match its digest", ErrIntegrity, f.Name)
	}
	if err := root.Chmod(f.Name, 0o400); err != nil {
		return fmt.Errorf("%w: set file mode: %w", ErrStorage, err)
	}
	return nil
}

// stallReader cancels a download whose body delivers nothing for too long.
type stallReader struct {
	r     io.Reader
	timer *time.Timer
	d     time.Duration
}

// newStallReader wraps r; cancel runs when no byte arrives within d.
func newStallReader(r io.Reader, cancel context.CancelFunc, d time.Duration) *stallReader {
	return &stallReader{r: r, d: d, timer: time.AfterFunc(d, cancel)}
}

// Read reads from the wrapped reader and restarts the stall timer.
func (s *stallReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		s.timer.Reset(s.d)
	}
	return n, err
}

// stop disarms the timer.
func (s *stallReader) stop() { s.timer.Stop() }

// readAllLimited reads r completely and fails when it holds more than limit
// bytes.
func readAllLimited(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, &retryableError{err: fmt.Errorf("%w: read body: %w", ErrRegistry, err)}
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%w: response is larger than %d bytes", ErrIntegrity, limit)
	}
	return b, nil
}

// retryableError marks a failure that a new attempt may fix.
type retryableError struct{ err error }

// Error returns the text of the wrapped error.
func (e *retryableError) Error() string { return e.err.Error() }

// Unwrap returns the wrapped error.
func (e *retryableError) Unwrap() error { return e.err }

// withRetry runs op up to the configured number of attempts, with doubling
// backoff, as long as it fails with a retryable error.
func (c *registryClient) withRetry(ctx context.Context, what string, op func() error) error {
	delay := c.backoff
	var err error
	for attempt := 1; ; attempt++ {
		err = op()
		var re *retryableError
		if err == nil || !errors.As(err, &re) || attempt >= c.attempts || ctx.Err() != nil {
			break
		}
		c.log.LogAttrs(ctx, slog.LevelWarn, "ner model download failed, retrying",
			slog.String("what", what), slog.Int("attempt", attempt), slog.Duration("delay", delay))
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", ErrRegistry, ctx.Err())
		case <-time.After(delay):
		}
		delay *= 2
	}
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%w: %w", ErrRegistry, ctx.Err())
	}
	return err
}

// get requests /v2/<repo><p> and returns a 200 response. It obtains an
// anonymous pull token on the first 401 answer. Server errors and network
// errors are retryable; other statuses are not.
func (c *registryClient) get(ctx context.Context, p, accept string) (*http.Response, error) {
	for authed := false; ; authed = true {
		resp, err := c.do(ctx, p, accept)
		if err != nil {
			return nil, err
		}
		switch {
		case resp.StatusCode == http.StatusOK:
			return resp, nil
		case resp.StatusCode == http.StatusUnauthorized && !authed:
			challenge := resp.Header.Get("WWW-Authenticate")
			drainClose(resp.Body)
			if err := c.authenticate(ctx, challenge); err != nil {
				return nil, err
			}
		case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
			status := resp.StatusCode
			drainClose(resp.Body)
			return nil, &retryableError{err: fmt.Errorf("%w: status %d", ErrRegistry, status)}
		default:
			status := resp.StatusCode
			drainClose(resp.Body)
			return nil, fmt.Errorf("%w: status %d", ErrRegistry, status)
		}
	}
}

// do sends one request with the current token.
func (c *registryClient) do(ctx context.Context, p, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+c.host+"/v2/"+c.repo+p, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: build request: %w", ErrRegistry, err)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, &retryableError{err: fmt.Errorf("%w: request failed: %w", ErrRegistry, unwrapURLError(err))}
	}
	return resp, nil
}

// unwrapURLError drops the URL from a client error, so error text carries no
// request URL.
func unwrapURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// drainClose discards a little of a body and closes it, so the connection can
// be reused.
func drainClose(body io.ReadCloser) {
	_, _ = io.CopyN(io.Discard, body, 4096)
	_ = body.Close()
}

// authenticate fetches an anonymous pull token as the Bearer challenge
// directs. The token endpoint must be an https url on the registry host, so a
// registry cannot send the client to another server.
func (c *registryClient) authenticate(ctx context.Context, challenge string) error {
	scheme, params, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return fmt.Errorf("%w: registry requires an unsupported login", ErrRegistry)
	}
	fields := make(map[string]string)
	for _, kv := range challengeParamRe.FindAllStringSubmatch(params, -1) {
		fields[strings.ToLower(kv[1])] = kv[2]
	}
	realm, err := url.Parse(fields["realm"])
	if err != nil || realm.Scheme != "https" || realm.Host != c.host || realm.User != nil {
		return fmt.Errorf("%w: registry token endpoint is not an https url on the registry host", ErrRegistry)
	}
	q := realm.Query()
	if svc := fields["service"]; svc != "" {
		q.Set("service", svc)
	}
	q.Set("scope", "repository:"+c.repo+":pull")
	realm.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return fmt.Errorf("%w: build token request: %w", ErrRegistry, err)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return &retryableError{err: fmt.Errorf("%w: token request failed: %w", ErrRegistry, unwrapURLError(err))}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		return &retryableError{err: fmt.Errorf("%w: token status %d", ErrRegistry, resp.StatusCode)}
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: token status %d", ErrRegistry, resp.StatusCode)
	}
	body, err := readAllLimited(resp.Body, maxTokenBytes)
	if err != nil {
		return err
	}
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		return fmt.Errorf("%w: token response is not valid json", ErrRegistry)
	}
	c.token = tok.Token
	if c.token == "" {
		c.token = tok.AccessToken
	}
	if c.token == "" {
		return fmt.Errorf("%w: token response has no token", ErrRegistry)
	}
	return nil
}
