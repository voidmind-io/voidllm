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
	"strings"
	"time"

	"gopkg.in/yaml.v3"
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

// defaultHealthPort is the proxy port when no config names another one.
const defaultHealthPort = 8080

// healthcheck probes the server and returns nil when it is healthy. It does
// not load or validate the configuration: the port comes from -port, else
// from server.proxy.port of the config file (see resolveHealthPort), else
// 8080. A missing encryption key or license file must not make the probe fail.
func healthcheck(args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configPath := fs.String("config", "", "path to the voidllm.yaml the server runs with (only server.proxy.port is read)")
	port := fs.Int("port", 0, "proxy port to probe (default: server.proxy.port of the config, else 8080)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if *port < 0 || *port > 65535 {
		return fmt.Errorf("port %d out of range", *port)
	}
	ctx, cancel := context.WithTimeout(context.Background(), healthcheckTimeout)
	defer cancel()
	return probeHealth(ctx, healthClient(), healthURL(resolveHealthPort(*port, *configPath)))
}

// healthClient returns the HTTP client of the probe. It never follows
// redirects: only the server itself answering 200 counts as healthy.
func healthClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// resolveHealthPort returns the port to probe: flagPort when set, else
// server.proxy.port of the first readable config file (configPath,
// VOIDLLM_CONFIG, ./voidllm.yaml, /etc/voidllm/voidllm.yaml), else 8080.
// Only that one key is read; nothing else in the file is validated, and any
// problem falls back to the default.
func resolveHealthPort(flagPort int, configPath string) int {
	if flagPort > 0 {
		return flagPort
	}
	candidates := []string{configPath, os.Getenv("VOIDLLM_CONFIG"), "./voidllm.yaml", "/etc/voidllm/voidllm.yaml"}
	for _, p := range candidates {
		if p == "" {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var doc struct {
			Server struct {
				Proxy struct {
					Port string `yaml:"port"`
				} `yaml:"proxy"`
			} `yaml:"server"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return defaultHealthPort
		}
		n, err := strconv.Atoi(strings.TrimSpace(os.ExpandEnv(doc.Server.Proxy.Port)))
		if err != nil || n < 1 || n > 65535 {
			return defaultHealthPort
		}
		return n
	}
	return defaultHealthPort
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
