package mcp_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/mcp"
)

// urlMarker is planted in the user info, path and query of every target.
const urlMarker = "zzsecret"

func markedURL(origin string) string {
	return strings.Replace(origin, "://", "://"+urlMarker+"user:"+urlMarker+"pass@", 1) +
		"/" + urlMarker + "path?k=" + urlMarker + "query"
}

// hangingServer answers nothing until the test ends.
func hangingServer(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv
}

func statusServer(t *testing.T, status int, header map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for k, v := range header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTransportErrorsCarryNoURL(t *testing.T) {
	t.Parallel()

	hang := hangingServer(t)
	redirect := statusServer(t, http.StatusFound, map[string]string{"Location": "http://[" + urlMarker})
	unauthorized := statusServer(t, http.StatusUnauthorized, nil)
	broken := statusServer(t, http.StatusInternalServerError, nil)
	sse := statusServer(t, http.StatusNotFound, nil)

	// forwardStatus is the upstream status Forward passes through without an
	// error; zero means Forward must fail like every other operation.
	tests := []struct {
		name          string
		url           string
		timeout       time.Duration
		is            error
		want          string
		forwardStatus int
	}{
		{name: "refused", url: markedURL("http://127.0.0.1:1"), is: syscall.ECONNREFUSED, want: "http://127.0.0.1:1 failed: connection refused"},
		{name: "timeout", url: markedURL(hang.URL), timeout: 200 * time.Millisecond, is: context.DeadlineExceeded, want: hang.URL + " failed: timeout"},
		{name: "redirect", url: markedURL(redirect.URL), want: redirect.URL + " failed: transport failed"},
		{name: "invalid url", url: "http://" + urlMarker + "@host/%zz" + urlMarker, want: "invalid url"},
		{name: "unauthorized", url: markedURL(unauthorized.URL), want: "401", forwardStatus: http.StatusUnauthorized},
		{name: "server error", url: markedURL(broken.URL), want: "500", forwardStatus: http.StatusInternalServerError},
		{name: "sse", url: markedURL(sse.URL), is: mcp.ErrSSENotSupported, want: "SSE", forwardStatus: http.StatusNotFound},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			timeout := tc.timeout
			if timeout == 0 {
				timeout = 5 * time.Second
			}
			tr := mcp.NewHTTPTransport(tc.url, "none", "", "", timeout, mcp.SSRFPolicy{AllowAll: true},
				"", nil, nil, mcp.ClientInfo{Name: "t", Version: "t"}, "", time.Second)
			t.Cleanup(func() { _ = tr.Close() })
			call := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)

			check := func(op string, run func(context.Context) error) error {
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()
				err := run(ctx)
				switch {
				case err == nil:
					t.Errorf("%s: want error", op)
				case strings.Contains(err.Error(), urlMarker):
					t.Errorf("%s leaks the URL: %v", op, err)
				}
				return err
			}

			listErr := check("list", func(ctx context.Context) error {
				_, err := tr.ListTools(ctx)
				return err
			})
			if listErr != nil && !strings.Contains(listErr.Error(), tc.want) {
				t.Errorf("ListTools error %q lacks %q", listErr, tc.want)
			}
			if tc.is != nil && !errors.Is(listErr, tc.is) {
				t.Errorf("ListTools error %v is not %v", listErr, tc.is)
			}
			_ = check("probe", tr.ProbeReachable)
			_ = check("call", func(ctx context.Context) error {
				_, err := tr.Call(ctx, &mcp.CallRequest{Raw: call}, "")
				return err
			})
			_ = check("listen", func(ctx context.Context) error {
				return tr.Listen(ctx, func() {}, func() {})
			})

			if tc.forwardStatus == 0 {
				_ = check("forward", func(ctx context.Context) error {
					res, err := tr.Forward(ctx, call, mcp.MapHeader{})
					if err == nil {
						_ = res.Body.Close()
					}
					return err
				})
				return
			}
			// Forward passes the upstream status through once the protocol
			// version needs no probe.
			pinned := mcp.NewHTTPTransport(tc.url, "none", "", "", timeout, mcp.SSRFPolicy{AllowAll: true},
				"", nil, nil, mcp.ClientInfo{Name: "t", Version: "t"}, mcp.V20260728, time.Second)
			t.Cleanup(func() { _ = pinned.Close() })
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			res, err := pinned.Forward(ctx, call, mcp.MapHeader{})
			if err != nil {
				t.Fatalf("forward: %v", err)
			}
			if err := res.Body.Close(); err != nil {
				t.Errorf("close body: %v", err)
			}
			if res.Status != tc.forwardStatus {
				t.Errorf("forward status = %d, want %d", res.Status, tc.forwardStatus)
			}
		})
	}
}

func TestTransportErrorsKeepNetError(t *testing.T) {
	t.Parallel()

	tr := mcp.NewHTTPTransport(markedURL("http://127.0.0.1:1"), "none", "", "", time.Second, mcp.SSRFPolicy{AllowAll: true},
		"", nil, nil, mcp.ClientInfo{}, "", time.Second)
	t.Cleanup(func() { _ = tr.Close() })

	err := tr.ProbeReachable(context.Background())
	var netErr net.Error
	var opErr *net.OpError
	if !errors.As(err, &netErr) || !errors.As(err, &opErr) {
		t.Errorf("error %v lost its network type", err)
	}
}

func TestOAuthErrorsCarryNoURL(t *testing.T) {
	t.Parallel()

	var endpoint string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("k") {
		case "redirect":
			w.Header().Set("Location", "https://["+urlMarker)
			w.WriteHeader(http.StatusFound)
		case "401":
			w.WriteHeader(http.StatusUnauthorized)
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			// Discovery: an endpoint on another origin, carrying the marker.
			_, _ = w.Write([]byte(`{"token_endpoint":"` + endpoint + `"}`))
		}
	}))
	t.Cleanup(srv.Close)
	endpoint = "https://" + urlMarker + ".invalid/" + urlMarker
	manager := mcp.NewOAuthTokenManager(srv.Client())
	marked := func(mode string) string {
		return strings.Replace(markedURL(srv.URL), "k="+urlMarker+"query", "k="+mode+"&m="+urlMarker, 1)
	}

	tests := []struct {
		name string
		cfg  mcp.OAuthConfig
		want string
	}{
		{name: "token refused", cfg: mcp.OAuthConfig{TokenURL: markedURL("https://127.0.0.1:1")}, want: "connection refused"},
		{name: "token redirect", cfg: mcp.OAuthConfig{TokenURL: marked("redirect")}, want: "transport failed"},
		{name: "token 401", cfg: mcp.OAuthConfig{TokenURL: marked("401")}, want: "HTTP 401"},
		{name: "token 500", cfg: mcp.OAuthConfig{TokenURL: marked("500")}, want: "HTTP 500"},
		{name: "token invalid url", cfg: mcp.OAuthConfig{TokenURL: "https://" + urlMarker + "@h/%zz"}, want: "invalid url"},
		{name: "discovery refused", cfg: mcp.OAuthConfig{ServerURL: markedURL("https://127.0.0.1:1")}, want: "connection refused"},
		{name: "discovery foreign endpoint", cfg: mcp.OAuthConfig{ServerURL: srv.URL + "/" + urlMarker}, want: "not on the server origin"},
		{name: "discovery invalid url", cfg: mcp.OAuthConfig{ServerURL: "https://h/%zz" + urlMarker}, want: "https server url"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := manager.GetToken(context.Background(), tc.name, tc.cfg)
			if err == nil {
				t.Fatal("want error")
			}
			if !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), urlMarker) {
				t.Errorf("error = %q, want %q and no %q", err, tc.want, urlMarker)
			}
		})
	}
}
