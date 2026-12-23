package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/voidmind-io/voidllm/ner/internal/labels"
)

type countingReader struct {
	r     io.Reader
	reads atomic.Int32
}

func (c *countingReader) Read(p []byte) (int, error) {
	c.reads.Add(1)
	return c.r.Read(p)
}

func TestLicenseAndLoadingGate(t *testing.T) {
	var licensed atomic.Bool
	var seen []string
	s, err := New(Config{
		Deferred:      true,
		Licensed:      licensed.Load,
		OnInstance:    func(id string) { seen = append(seen, id) },
		Token:         []byte(testToken),
		MaxTexts:      1,
		MaxTotalBytes: 100,
		Timeout:       DefaultTimeout,
		MaxInflight:   1,
	})
	if err != nil {
		t.Fatal(err)
	}
	ready := func(auth string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
		req.Header.Set(InstanceHeader, "from-readyz")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	detect := func(auth string) (int, string, int32) {
		body := &countingReader{r: strings.NewReader(`{"texts":["x"]}`)}
		req := httptest.NewRequest(http.MethodPost, "/v1/detect", body)
		req.Header.Set(InstanceHeader, "from-detect")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code, rec.Body.String(), body.reads.Load()
	}
	auth := "Bearer " + testToken

	if code := do(t, s, http.MethodGet, "/healthz", "", "").Code; code != http.StatusOK {
		t.Errorf("healthz = %d", code)
	}
	if code, body := ready(""); code != 503 || body != `{"status":"license_required"}` {
		t.Errorf("readyz without license = %d %s", code, body)
	}
	if code, _, reads := detect("Bearer wrong-token-wrong-token"); code != 401 || reads != 0 {
		t.Errorf("wrong token = %d, %d body reads", code, reads)
	}
	if len(seen) != 0 {
		t.Errorf("instance header taken from unauthenticated requests: %v", seen)
	}
	if code, body, reads := detect(auth); code != 403 || body != `{"error":"license_required"}` || reads != 0 {
		t.Errorf("unlicensed detect = %d %s, %d body reads", code, body, reads)
	}

	licensed.Store(true)
	if code, body := ready(auth); code != 503 || body != `{"status":"loading"}` {
		t.Errorf("readyz while loading = %d %s", code, body)
	}
	if code, body, reads := detect(auth); code != 503 || body != `{"error":"loading"}` || reads != 0 {
		t.Errorf("detect while loading = %d %s, %d body reads", code, body, reads)
	}

	s.SetModel(Model{Detector: &fakeDetector{}, ID: "m@sha256:abc", SHA256: "abc", Labels: labels.NewSet(labels.Person)})
	if code, body := ready(""); code != 200 || !strings.Contains(body, `"sha256":"abc"`) {
		t.Errorf("readyz = %d %s", code, body)
	}
	if code, body, _ := detect(auth); code != 200 || !strings.Contains(body, "m@sha256:abc") {
		t.Errorf("detect = %d %s", code, body)
	}
	want := "from-detect,from-readyz,from-detect,from-detect"
	if got := strings.Join(seen, ","); got != want {
		t.Errorf("instance ids = %s, want %s", got, want)
	}

	licensed.Store(false)
	if code, _, _ := detect(auth); code != 403 {
		t.Errorf("detect after the license ended = %d", code)
	}
}

func TestDetectorRequiredUnlessDeferred(t *testing.T) {
	if _, err := New(Config{Token: []byte(testToken), MaxTexts: 1, MaxTotalBytes: 1, Timeout: 1, MaxInflight: 1}); err == nil {
		t.Fatal("want error without a detector")
	}
}
