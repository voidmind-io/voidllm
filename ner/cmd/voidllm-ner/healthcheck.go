// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// healthTimeout bounds the health check.
const healthTimeout = 5 * time.Second

// runHealthcheck asks a serve mode helper on this host for /healthz. It reads
// the same environment variables as serve, so a container health check needs
// no arguments. A helper without a license or still loading is healthy.
func runHealthcheck(args []string, lookup func(string) string) error {
	var socket, listen, cert string
	fs := flag.NewFlagSet("voidllm-ner healthcheck", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&socket, "socket", "", "Unix socket the helper listens on")
	fs.StringVar(&listen, "listen", "", "TCP address the helper listens on")
	fs.StringVar(&cert, "tls-cert", "", "set when the helper speaks TLS")
	if err := parseWithEnv(fs, args, lookup); err != nil {
		return err
	}
	if (socket == "") == (listen == "") {
		return errors.New("set exactly one of -socket and -listen")
	}
	transport := &http.Transport{DisableKeepAlives: true}
	url := "http://voidllm-ner/healthz"
	if socket != "" {
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}
	} else {
		host, port, err := net.SplitHostPort(listen)
		if err != nil {
			return fmt.Errorf("listen address: %w", err)
		}
		// A wildcard address is reached through loopback.
		if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
			host = "127.0.0.1"
			if ip != nil && ip.To4() == nil {
				host = "::1"
			}
		}
		url = "http://" + net.JoinHostPort(host, port) + "/healthz"
		if cert != "" {
			url = "https://" + net.JoinHostPort(host, port) + "/healthz"
			// The certificate names the service, not the loopback address,
			// and the request carries no secret: only liveness is asked.
			transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true} //nolint:gosec // local liveness probe
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), healthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	// A redirect is not an answer of the helper: it is reported as its status.
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("health check: %w", err)
	}
	if err := resp.Body.Close(); err != nil {
		return fmt.Errorf("close response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health check: status %d", resp.StatusCode)
	}
	return nil
}
