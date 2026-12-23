package nertest

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Modes of a fake detection service.
const (
	// ServiceReady answers like a ready, licensed helper.
	ServiceReady = "ready"
	// ServiceLoading is a helper that still loads its model.
	ServiceLoading = "loading"
	// ServiceUnlicensed is a helper without a valid license.
	ServiceUnlicensed = "license_required"
	// ServiceHang answers nothing until the test ends or the mode changes.
	ServiceHang = "hang"
	// ServiceRedirect answers every request with a redirect to RedirectTo.
	ServiceRedirect = "redirect"
	// ServiceGarbled answers /readyz with a success that says nothing.
	ServiceGarbled = "garbled"
)

// ServiceSHA is the model hash a fake detection service reports by default.
const ServiceSHA = "ef23ef23ef23ef23ef23ef23ef23ef23ef23ef23ef23ef23ef23ef23ef23ef23"

// Service is an in-process stand-in for a helper in service mode, on a Unix
// socket or over HTTPS. Set its behavior with the Set methods.
type Service struct {
	token string

	mu         sync.Mutex
	mode       string
	sha        string
	labels     []string
	names      []string
	redirectTo string
	release    chan struct{}
	srv        *httptest.Server
	network    string
	address    string
	texts      []string
	instances  []string
	probers    []string
	requested  []string
	requests   int
	bodies     []string
	gate       func(path, body string)
	answer     func(path string) (status int, body string)
}

// NewService returns a fake detection service that accepts token. Start it
// with StartUnix or StartTLS.
func NewService(t testing.TB, token string) *Service {
	t.Helper()
	s := &Service{
		token:   token,
		mode:    ServiceReady,
		sha:     ServiceSHA,
		labels:  []string{"ADDRESS", "LOCATION", "ORG", "PERSON"},
		release: make(chan struct{}),
	}
	t.Cleanup(s.Stop)
	return s
}

// StartUnix serves on a new Unix socket and returns its path.
func (s *Service) StartUnix(t testing.TB) string {
	t.Helper()
	// A short directory: the path of a Unix socket is limited.
	dir, err := os.MkdirTemp("", "ns")
	if err != nil {
		t.Fatalf("socket dir: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	s.network, s.address = "unix", filepath.Join(dir, "s.sock")
	s.start(t)
	return s.address
}

// StartTLS serves HTTPS on the loopback interface. It returns the base URL and
// a CA file that trusts the certificate.
func (s *Service) StartTLS(t testing.TB) (url, caFile string) {
	t.Helper()
	s.network, s.address = "tcp", "127.0.0.1:0"
	s.start(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	caFile = filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.srv.Certificate().Raw})
	if err := os.WriteFile(caFile, pemBytes, 0o600); err != nil {
		t.Fatalf("write ca file: %v", err)
	}
	return s.srv.URL, caFile
}

// Restart serves again on the same address after Stop.
func (s *Service) Restart(t testing.TB) {
	t.Helper()
	s.start(t)
}

func (s *Service) start(t testing.TB) {
	t.Helper()
	ln, err := net.Listen(s.network, s.address)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	if err := srv.Listener.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	srv.Listener = ln
	// Handshakes that a test makes fail on purpose are not worth a log line.
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	if s.network == "tcp" {
		s.address = ln.Addr().String()
		srv.StartTLS()
	} else {
		srv.Start()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.srv = srv
}

// Stop closes the listener and every connection. It may be called again.
func (s *Service) Stop() {
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	close(s.release)
	s.release = make(chan struct{})
	s.mu.Unlock()
	if srv != nil {
		srv.CloseClientConnections()
		srv.Close()
	}
}

// SetMode sets the behavior, one of the Service constants.
func (s *Service) SetMode(mode string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mode = mode
	close(s.release)
	s.release = make(chan struct{})
}

// SetSHA sets the model hash the service reports.
func (s *Service) SetSHA(sha string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sha = sha
}

// SetLabels sets the labels the model of the service supports.
func (s *Service) SetLabels(labels ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.labels = labels
}

// SetNames sets the values the service reports as PERSON.
func (s *Service) SetNames(names ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.names = names
}

// SetRedirect makes every request answer with a redirect to url.
func (s *Service) SetRedirect(url string) {
	s.mu.Lock()
	s.redirectTo = url
	s.mu.Unlock()
	s.SetMode(ServiceRedirect)
}

// Bodies returns the body of every request that had one, whether or not the
// caller was accepted.
func (s *Service) Bodies() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bodies...)
}

// SetGate makes every request call gate with its path and body before the
// service looks at its own state, so that a test can hold a request and change
// the service meanwhile. Nil removes it.
func (s *Service) SetGate(gate func(path, body string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate = gate
}

// SetAnswer overrides answers: a request for which answer returns a status
// other than 0 gets that status and body. Nil removes it.
func (s *Service) SetAnswer(answer func(path string) (status int, body string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = answer
}

// Texts returns every text the service received, in order.
func (s *Service) Texts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.texts...)
}

// Instances returns the instance header of every authorized detection request.
func (s *Service) Instances() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.instances...)
}

// Probers returns the instance header of every /readyz request that carried
// the token.
func (s *Service) Probers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.probers...)
}

// SetToken changes the token the service accepts.
func (s *Service) SetToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = token
}

// RequestedLabels returns the labels of the last detection request with texts.
func (s *Service) RequestedLabels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requested...)
}

// Requests returns the number of requests of any kind.
func (s *Service) Requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

type serviceSpan struct {
	Index int     `json:"index"`
	Start int     `json:"start"`
	End   int     `json:"end"`
	Type  string  `json:"type"`
	Score float64 `json:"score"`
}

func (s *Service) serve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Texts  *[]string `json:"texts"`
		Labels []string  `json:"labels"`
	}
	// The body is recorded before anything is decided about the caller, so that
	// a test can show that no text arrived at all.
	body, decodeErr := io.ReadAll(r.Body)
	if decodeErr == nil && r.Method == http.MethodPost {
		decodeErr = json.Unmarshal(body, &req)
	}
	s.mu.Lock()
	if len(body) > 0 {
		s.bodies = append(s.bodies, string(body))
	}
	gate := s.gate
	s.mu.Unlock()
	if gate != nil {
		gate(r.URL.Path, string(body))
	}
	s.mu.Lock()
	s.requests++
	answer := s.answer
	mode, sha, labels, names := s.mode, s.sha, s.labels, s.names
	release, redirectTo, token := s.release, s.redirectTo, s.token
	authorized := r.Header.Get("Authorization") == "Bearer "+token
	if authorized && r.URL.Path == "/readyz" {
		s.probers = append(s.probers, r.Header.Get("X-VoidLLM-Instance"))
	}
	s.mu.Unlock()

	reply := func(status int, body map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			return
		}
	}
	if answer != nil {
		if status, text := answer(r.URL.Path); status != 0 {
			w.WriteHeader(status)
			if _, err := io.WriteString(w, text); err != nil {
				return
			}
			return
		}
	}
	switch mode {
	case ServiceHang:
		select {
		case <-release:
		case <-r.Context().Done():
		}
		return
	case ServiceRedirect:
		http.Redirect(w, r, redirectTo+r.URL.Path, http.StatusTemporaryRedirect)
		return
	}
	if r.URL.Path == "/readyz" {
		switch mode {
		case ServiceReady:
			reply(http.StatusOK, map[string]any{"status": "ready", "model": "fake@sha256:" + sha, "sha256": sha, "labels": labels})
		case ServiceGarbled:
			reply(http.StatusOK, map[string]any{})
		default:
			reply(http.StatusServiceUnavailable, map[string]any{"status": mode})
		}
		return
	}
	if !authorized {
		reply(http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	s.mu.Lock()
	s.instances = append(s.instances, r.Header.Get("X-VoidLLM-Instance"))
	if req.Texts != nil {
		s.texts = append(s.texts, *req.Texts...)
		s.requested = req.Labels
	}
	s.mu.Unlock()
	switch {
	case mode == ServiceUnlicensed:
		reply(http.StatusForbidden, map[string]any{"error": ServiceUnlicensed})
	case mode == ServiceLoading:
		reply(http.StatusServiceUnavailable, map[string]any{"error": ServiceLoading})
	case decodeErr != nil || req.Texts == nil:
		reply(http.StatusUnprocessableEntity, map[string]any{"error": "texts_required"})
	default:
		spans := []serviceSpan{}
		for i, text := range *req.Texts {
			for _, name := range names {
				if at := strings.Index(text, name); at >= 0 {
					spans = append(spans, serviceSpan{Index: i, Start: at, End: at + len(name), Type: "PERSON", Score: 0.95})
				}
			}
		}
		reply(http.StatusOK, map[string]any{"model": "fake@sha256:" + sha, "spans": spans})
	}
}
