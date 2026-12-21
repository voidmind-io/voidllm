// Package server serves the /v1/detect contract over a Unix socket. It never
// logs or stores request content: log lines are static messages with counts
// and latencies.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/voidmind-io/voidllm/ner/internal/labels"
	"github.com/voidmind-io/voidllm/ner/internal/model"
	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

// Defaults for Config limits.
const (
	// DefaultMaxTexts is the default limit of texts per request.
	DefaultMaxTexts = 512
	// DefaultMaxTotalBytes is the default limit of summed text bytes per request.
	DefaultMaxTotalBytes = 4 << 20
	// DefaultTimeout is the default per-request deadline.
	DefaultTimeout = 30 * time.Second
	// DefaultMinScore is used when a request carries no min_score.
	DefaultMinScore = 0.5
	// MinTokenLength is the shortest accepted bearer token.
	MinTokenLength = 16
)

// maxEscapeFactor is the worst growth of a JSON string when every character
// is written as a \u escape (6 bytes for 1 byte of text).
const maxEscapeFactor = 6

// bodyOverhead is the allowance for JSON framing on top of the escaped text
// when sizing the body limit.
const bodyOverhead = 64 << 10

// Config configures a Server.
type Config struct {
	// Detector runs the model.
	Detector model.Detector
	// ModelID is reported by /readyz and in every detect response.
	ModelID string
	// ModelSHA256 is the hex digest of the model, reported by /readyz.
	ModelSHA256 string
	// Labels are the contract labels the model supports.
	Labels labels.Set
	// Token is the required bearer token.
	Token []byte
	// MaxTexts limits the texts per request.
	MaxTexts int
	// MaxTotalBytes limits the summed text bytes per request.
	MaxTotalBytes int
	// Timeout is the deadline of one detect request: reading the body, waiting
	// for a worker and inference.
	Timeout time.Duration
	// MaxInflight limits the detect requests admitted at once, whether running
	// or waiting for a free worker. There is no queue beyond it: the next
	// request is rejected with 503 immediately.
	MaxInflight int
	// Logger receives content-free operational lines.
	Logger *slog.Logger
}

// Server is the HTTP handler and listener wrapper of the helper.
type Server struct {
	cfg       Config
	tokenHash [sha256.Size]byte
	inflight  chan struct{}
	http      *http.Server
	// baseCtx is the parent of every request context; Shutdown cancels it
	// when the graceful phase runs out of time.
	baseCtx context.Context
	cancel  context.CancelFunc
	// drainTimeout bounds the wait for handlers after a forced stop.
	drainTimeout time.Duration
	// shutdownOnce makes Shutdown idempotent: later calls return the result of
	// the first without waiting again.
	shutdownOnce sync.Once
	shutdownErr  error
	// beforeWrite is called after the response is encoded and before the
	// final deadline check. Tests use it to let the deadline pass there.
	beforeWrite func()
}

// ErrHandlersRunning is returned by Shutdown when a request handler is still
// running after the forced stop. The detector must not be closed then.
var ErrHandlersRunning = errors.New("request handlers are still running")

// defaultDrainTimeout is how long Shutdown waits for handlers after canceling their
// contexts.
const defaultDrainTimeout = 30 * time.Second

// New validates cfg and builds a Server.
func New(cfg Config) (*Server, error) {
	if cfg.Detector == nil {
		return nil, errors.New("detector is required")
	}
	if len(cfg.Token) < MinTokenLength {
		return nil, fmt.Errorf("token must be at least %d bytes", MinTokenLength)
	}
	if cfg.MaxTexts < 1 || cfg.MaxTotalBytes < 1 || cfg.Timeout <= 0 || cfg.MaxInflight < 1 {
		return nil, errors.New("limits must be positive")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	s := &Server{
		cfg:          cfg,
		tokenHash:    sha256.Sum256(cfg.Token),
		inflight:     make(chan struct{}, cfg.MaxInflight),
		drainTimeout: defaultDrainTimeout,
	}
	clear(cfg.Token)
	s.cfg.Token = nil
	s.baseCtx, s.cancel = context.WithCancel(context.Background())
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.HandleFunc("POST /v1/detect", s.detect)
	s.http = &http.Server{
		Handler:           s.recoverer(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       cfg.Timeout + 5*time.Second,
		WriteTimeout:      cfg.Timeout + 10*time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
		BaseContext:       func(net.Listener) context.Context { return s.baseCtx },
	}
	return s, nil
}

// Serve accepts connections on ln until Shutdown. It returns nil after a
// graceful shutdown.
func (s *Server) Serve(ln net.Listener) error {
	if err := s.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

// Shutdown stops accepting requests and waits for running ones until ctx
// ends. Then it cancels the context of every request still running and waits
// for all handlers to return, so the caller can close the detector safely. It
// returns the shutdown error, joined with ErrHandlersRunning when a handler
// did not return in time; in that case the detector must stay open. Only the
// first call does the work; later calls return its result at once.
func (s *Server) Shutdown(ctx context.Context) error {
	s.shutdownOnce.Do(func() { s.shutdownErr = s.shutdown(ctx) })
	return s.shutdownErr
}

func (s *Server) shutdown(ctx context.Context) error {
	err := s.http.Shutdown(ctx)
	if err != nil {
		err = fmt.Errorf("shutdown: %w", err)
	}
	s.cancel()
	timer := time.NewTimer(s.drainTimeout)
	defer timer.Stop()
	for range cap(s.inflight) {
		select {
		case s.inflight <- struct{}{}:
		case <-timer.C:
			return errors.Join(err, ErrHandlersRunning)
		}
	}
	return err
}

// Handler returns the HTTP handler, for tests.
func (s *Server) Handler() http.Handler { return s.http.Handler }

type detectRequest struct {
	Texts    *[]string `json:"texts"`
	Labels   []string  `json:"labels"`
	MinScore *float64  `json:"min_score"`
}

type detectResponse struct {
	Model string       `json:"model"`
	Spans []spans.Span `json:"spans"`
}

type readyResponse struct {
	Status string   `json:"status"`
	Model  string   `json:"model"`
	SHA256 string   `json:"sha256"`
	Labels []string `json:"labels"`
}

type errorResponse struct {
	Error string `json:"error"`
}

func writeJSON[T any](w http.ResponseWriter, status int, v T) {
	body, err := json.Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	writeBody(w, status, body)
}

func writeBody(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		return
	}
}

func fail(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, errorResponse{Error: code})
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func (s *Server) readyz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, readyResponse{
		Status: "ready",
		Model:  s.cfg.ModelID,
		SHA256: s.cfg.ModelSHA256,
		Labels: s.cfg.Labels.Sorted(),
	})
}

// recoverer turns a handler panic into a 500 without logging the panic value,
// which could carry request content.
func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.cfg.Logger.LogAttrs(r.Context(), slog.LevelError, "handler panic recovered")
				fail(w, http.StatusInternalServerError, "internal_error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) authorized(r *http.Request) bool {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return false
	}
	got := sha256.Sum256([]byte(h[len(prefix):]))
	return subtle.ConstantTimeCompare(got[:], s.tokenHash[:]) == 1
}

func (s *Server) detect(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	status, nTexts, nBytes, nSpans := s.handleDetect(w, r)
	s.cfg.Logger.LogAttrs(r.Context(), slog.LevelInfo, "detect request",
		slog.Int("status", status),
		slog.Int("texts", nTexts),
		slog.Int("bytes", nBytes),
		slog.Int("spans", nSpans),
		slog.Duration("latency", time.Since(start)),
	)
}

// handleDetect writes the response and returns the status and counts for the
// access line.
func (s *Server) handleDetect(w http.ResponseWriter, r *http.Request) (status, nTexts, nBytes, nSpans int) {
	reply := func(code int, msg string) (int, int, int, int) {
		fail(w, code, msg)
		return code, nTexts, nBytes, 0
	}
	if !s.authorized(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		return reply(http.StatusUnauthorized, "unauthorized")
	}
	select {
	case s.inflight <- struct{}{}:
		defer func() { <-s.inflight }()
	default:
		return reply(http.StatusServiceUnavailable, "busy")
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.Timeout)
	defer cancel()
	// The deadline covers reading the body too.
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(s.cfg.Timeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return reply(http.StatusInternalServerError, "internal_error")
	}

	limit := int64(s.cfg.MaxTotalBytes)*maxEscapeFactor + bodyOverhead
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	var req detectRequest
	if code, msg := decodeBody(r.Body, &req); code != 0 {
		return reply(code, msg)
	}
	if ctx.Err() != nil {
		return reply(http.StatusGatewayTimeout, "timeout")
	}
	if req.Texts == nil {
		return reply(http.StatusUnprocessableEntity, "texts_required")
	}
	texts := *req.Texts
	nTexts = len(texts)
	if nTexts > s.cfg.MaxTexts {
		return reply(http.StatusRequestEntityTooLarge, "too_many_texts")
	}
	for _, t := range texts {
		nBytes += len(t)
	}
	if nBytes > s.cfg.MaxTotalBytes {
		return reply(http.StatusRequestEntityTooLarge, "texts_too_large")
	}
	want, _, ok := s.cfg.Labels.Resolve(req.Labels)
	if !ok {
		return reply(http.StatusUnprocessableEntity, "unsupported_label")
	}
	if want.Len() == 0 {
		return reply(http.StatusUnprocessableEntity, "no_labels")
	}
	minScore := DefaultMinScore
	if req.MinScore != nil {
		minScore = *req.MinScore
	}
	if !(minScore >= 0 && minScore <= 1) {
		return reply(http.StatusUnprocessableEntity, "invalid_min_score")
	}

	found, err := s.cfg.Detector.Detect(ctx, texts, want.Sorted(), minScore)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return reply(http.StatusGatewayTimeout, "timeout")
		}
		if errors.Is(err, context.Canceled) {
			return reply(499, "canceled")
		}
		s.cfg.Logger.LogAttrs(ctx, slog.LevelError, "detection failed")
		return reply(http.StatusInternalServerError, "inference_failed")
	}
	if err := spans.Validate(texts, found); err != nil {
		s.cfg.Logger.LogAttrs(ctx, slog.LevelError, "span validation failed")
		return reply(http.StatusInternalServerError, "invalid_spans")
	}
	if found == nil {
		found = []spans.Span{}
	}
	body, err := json.Marshal(detectResponse{Model: s.cfg.ModelID, Spans: found})
	if err != nil {
		return reply(http.StatusInternalServerError, "internal_error")
	}
	if s.beforeWrite != nil {
		s.beforeWrite()
	}
	// The deadline is checked last, right before the answer leaves, so work
	// that finished late never turns into a 200.
	if ctx.Err() != nil {
		return reply(http.StatusGatewayTimeout, "timeout")
	}
	writeBody(w, http.StatusOK, body)
	return http.StatusOK, nTexts, nBytes, len(found)
}

// decodeBody decodes exactly one JSON value into v. It returns a non-zero
// HTTP status and a static error code on failure.
func decodeBody(body io.Reader, v *detectRequest) (int, string) {
	data, err := io.ReadAll(body)
	if err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return http.StatusGatewayTimeout, "timeout"
		}
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return http.StatusRequestEntityTooLarge, "body_too_large"
		}
		return http.StatusBadRequest, "invalid_json"
	}
	if !utf8.Valid(data) {
		return http.StatusUnprocessableEntity, "invalid_utf8"
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(v); err != nil {
		return http.StatusBadRequest, "invalid_json"
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return http.StatusBadRequest, "invalid_json"
	}
	return 0, ""
}
