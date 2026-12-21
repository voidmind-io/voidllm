package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
)

// healthcheckTimeout bounds the whole probe, including connecting.
const healthcheckTimeout = 3 * time.Second

// runHealthcheck is the entry point for the "healthcheck" subcommand. It
// probes the local /healthz endpoint and exits 0 when the server answers 200
// and 1 otherwise. It needs no shell or HTTP client in the image, which is
// what lets a distroless image declare a health check.
func runHealthcheck(args []string) {
	if err := healthcheck(args); err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("healthy")
}

// healthcheck probes the server and returns nil when it is healthy. The port
// is resolved like the server resolves it: the config file (-config,
// VOIDLLM_CONFIG, ./voidllm.yaml or /etc/voidllm/voidllm.yaml) and its
// defaults, so the probe also works without any config file.
func healthcheck(args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configPath := fs.String("config", "", "path to voidllm.yaml config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	cfg, _, err := config.Load(*configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), healthcheckTimeout)
	defer cancel()
	return probeHealth(ctx, http.DefaultClient, healthURL(cfg.Server.Proxy.Port))
}

// healthURL returns the loopback liveness URL for the given proxy port.
func healthURL(port int) string {
	return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/healthz"
}

// probeHealth issues one GET to url and returns nil only for a 200 answer.
func probeHealth(ctx context.Context, client *http.Client, url string) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("probe: %w", err)
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)); err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unhealthy: status %d", resp.StatusCode)
	}
	return nil
}
