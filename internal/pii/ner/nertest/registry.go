package nertest

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Layer media types and keys of the model artifact; they mirror the ones the
// publishing workflow uses.
const (
	mediaTypeManifest = "application/vnd.oci.image.manifest.v1+json"
	mediaTypeConfig   = "application/vnd.voidllm.ner.model.config.v1+json"
	mediaTypeFile     = "application/vnd.voidllm.ner.model.file.v1"
	mediaTypeLicense  = "application/vnd.voidllm.ner.model.license.v1"
	titleKey          = "org.opencontainers.image.title"
	token             = "test-token"
)

// Layer describes one file of a test artifact.
type Layer struct {
	// Name is the file name (also the layer title).
	Name string
	// SHA256 is the lowercase hex hash of the content.
	SHA256 string
	// Size is the content size.
	Size int64
}

// Registry is a minimal OCI registry over TLS that serves one model artifact
// in the anonymous bearer token flow of ghcr.io. It is test support.
type Registry struct {
	// Server is the TLS server; its Listener address is the registry host.
	Server *httptest.Server
	// Repo is the repository path the artifact is served under.
	Repo string
	// ManifestDigest is the digest of the served manifest.
	ManifestDigest string
	// Layers lists the files of the artifact in name order.
	Layers []Layer

	// ManifestOverride, when set, replaces the manifest body that is served.
	ManifestOverride []byte
	// Challenge, when set, replaces the WWW-Authenticate header values of a 401
	// answer; "{HOST}" stands for the registry host.
	Challenge []string
	// TokenHook and ManifestHook, when set, run for every token or manifest
	// request; returning true means the hook answered the request itself.
	TokenHook, ManifestHook func(w http.ResponseWriter, r *http.Request) bool
	// BlobHook, when set, runs for every blob request; returning true means it
	// answered the request itself.
	BlobHook func(w http.ResponseWriter, r *http.Request, digest string, attempt int) bool

	manifest []byte
	blobs    map[string][]byte

	mu         sync.Mutex
	attempts   map[string]int
	tokenCalls atomic.Int64
	manifests  atomic.Int64
	blobCalls  atomic.Int64
}

// NewRegistry starts a registry that serves files as the artifact of repo.
// The title of every layer is the file name; a file named NOTICE.txt gets the
// license media type.
func NewRegistry(t *testing.T, repo, id, kind string, files map[string][]byte) *Registry {
	t.Helper()
	r := &Registry{Repo: repo, blobs: make(map[string][]byte), attempts: make(map[string]int)}

	cfg, err := json.Marshal(map[string]string{"id": id, "kind": kind})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	cfgDigest := digestOf(cfg)
	r.blobs[cfgDigest] = cfg

	var layers []descriptor
	for _, name := range sortedNames(files) {
		content := files[name]
		d := digestOf(content)
		r.blobs[d] = content
		mt := mediaTypeFile
		if name == "NOTICE.txt" {
			mt = mediaTypeLicense
		}
		layers = append(layers, descriptor{MediaType: mt, Digest: d, Size: int64(len(content)), Annotations: map[string]string{titleKey: name}})
		r.Layers = append(r.Layers, Layer{Name: name, SHA256: strings.TrimPrefix(d, "sha256:"), Size: int64(len(content))})
	}
	r.manifest, err = json.Marshal(manifestDoc{
		SchemaVersion: 2,
		MediaType:     mediaTypeManifest,
		Config:        descriptor{MediaType: mediaTypeConfig, Digest: cfgDigest, Size: int64(len(cfg))},
		Layers:        layers,
	})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	r.ManifestDigest = digestOf(r.manifest)

	r.Server = httptest.NewTLSServer(http.HandlerFunc(r.handle))
	t.Cleanup(r.Server.Close)
	return r
}

// Host returns the host:port of the registry.
func (r *Registry) Host() string { return r.Server.Listener.Addr().String() }

// Client returns an HTTP client that trusts the registry certificate and uses
// no proxy.
func (r *Registry) Client() *http.Client { return r.Server.Client() }

// TLSConfig returns a client TLS configuration that trusts the registry.
func (r *Registry) TLSConfig() *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(r.Server.Certificate())
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
}

// CertPEM returns the PEM encoded registry certificate.
func (r *Registry) CertPEM() []byte {
	return pemCert(r.Server.Certificate().Raw)
}

// Manifest returns the manifest body the registry serves by default.
func (r *Registry) Manifest() []byte { return r.manifest }

// Requests returns the number of token, manifest and blob requests so far.
func (r *Registry) Requests() (tokens, manifests, blobs int) {
	return int(r.tokenCalls.Load()), int(r.manifests.Load()), int(r.blobCalls.Load())
}

// handle serves the token endpoint, manifests and blobs.
func (r *Registry) handle(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path == "/token" {
		r.tokenCalls.Add(1)
		if r.TokenHook != nil && r.TokenHook(w, req) {
			return
		}
		if req.URL.Query().Get("scope") != "repository:"+r.Repo+":pull" {
			http.Error(w, "bad scope", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
		return
	}
	if req.Header.Get("Authorization") != "Bearer "+token {
		r.Unauthorized(w, req)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	prefix := "/v2/" + r.Repo + "/"
	rest, ok := strings.CutPrefix(req.URL.Path, prefix)
	if !ok {
		http.NotFound(w, req)
		return
	}
	switch {
	case strings.HasPrefix(rest, "manifests/"):
		r.manifests.Add(1)
		if r.ManifestHook != nil && r.ManifestHook(w, req) {
			return
		}
		if strings.TrimPrefix(rest, "manifests/") != r.ManifestDigest || !strings.Contains(req.Header.Get("Accept"), mediaTypeManifest) {
			http.NotFound(w, req)
			return
		}
		body := r.manifest
		if r.ManifestOverride != nil {
			body = r.ManifestOverride
		}
		w.Header().Set("Content-Type", mediaTypeManifest)
		_, _ = w.Write(body)
	case strings.HasPrefix(rest, "blobs/"):
		r.blobCalls.Add(1)
		digest := strings.TrimPrefix(rest, "blobs/")
		r.mu.Lock()
		r.attempts[digest]++
		attempt := r.attempts[digest]
		r.mu.Unlock()
		if r.BlobHook != nil && r.BlobHook(w, req, digest, attempt) {
			return
		}
		content, found := r.blobs[digest]
		if !found {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(content)
	default:
		http.NotFound(w, req)
	}
}

// Unauthorized answers 401 with the configured challenge.
func (r *Registry) Unauthorized(w http.ResponseWriter, req *http.Request) {
	values := r.Challenge
	if values == nil {
		values = []string{`Bearer realm="https://{HOST}/token",service="test"`}
	}
	for _, v := range values {
		w.Header().Add("WWW-Authenticate", strings.ReplaceAll(v, "{HOST}", req.Host))
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// Blob returns the stored content of a blob digest.
func (r *Registry) Blob(digest string) []byte { return r.blobs[digest] }

// digestOf returns the "sha256:<hex>" digest of b.
func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// sortedNames returns the keys of files in ascending order.
func sortedNames(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// pemCert encodes a DER certificate as PEM.
func pemCert(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// descriptor is an OCI content descriptor.
type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// manifestDoc is the manifest of a test artifact.
type manifestDoc struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType"`
	Config        descriptor   `json:"config"`
	Layers        []descriptor `json:"layers"`
}
