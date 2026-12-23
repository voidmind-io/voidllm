package ner

import (
	"crypto/tls"
	"log/slog"
	"net/http"
	"testing"
)

func TestRemoteTransport(t *testing.T) {
	t.Parallel()
	b, err := newRemoteBackend(RemoteOptions{URL: "https://ner.example:8443", ModelSHA256: testSHA}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Client{b.client, b.probes} {
		tr, ok := c.http.Transport.(*http.Transport)
		if !ok {
			t.Fatal("unexpected transport")
		}
		if tr.Proxy != nil || tr.DisableKeepAlives || tr.MaxConnsPerHost <= 0 ||
			tr.TLSClientConfig.MinVersion != tls.VersionTLS12 || tr.TLSClientConfig.InsecureSkipVerify {
			t.Errorf("transport = proxy %v, conns %d, tls %+v", tr.Proxy != nil, tr.MaxConnsPerHost, tr.TLSClientConfig)
		}
		if c.http.CheckRedirect == nil {
			t.Error("redirects are followed")
		}
	}
	if b.opts.Entitled() {
		t.Error("a missing license check must refuse")
	}
}
