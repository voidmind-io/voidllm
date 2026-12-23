package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
)

// runNER is the entry point for the "ner" subcommand. It dispatches to pull
// based on the first positional argument.
func runNER(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, nerUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "pull":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runNERPull(ctx, args[1:], os.Stdout, os.Stderr, modelstore.LookupModel, nil); err != nil {
			fmt.Fprintf(os.Stderr, "ner pull: %v\n", err)
			stop()
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "ner: unknown subcommand %q\n", args[0])
		fmt.Fprint(os.Stderr, nerUsage)
		os.Exit(1)
	}
}

// nerUsage is the usage text of the ner subcommand.
const nerUsage = `Usage: voidllm ner <subcommand> [flags]

Subcommands:
  pull    Download and verify a NER model into a directory (for offline transfer)
`

// runNERPull downloads and verifies a catalog model into a cache directory
// and prints the model directory to stdout. lookup resolves the catalog id;
// a nil client uses the default client that honors HTTPS_PROXY and NO_PROXY.
func runNERPull(ctx context.Context, args []string, stdout, stderr io.Writer, lookup func(string) (modelstore.Model, error), client *http.Client) error {
	fs := flag.NewFlagSet("ner pull", flag.ContinueOnError)
	fs.SetOutput(stderr)
	modelID := fs.String("model", modelstore.DefaultModelID, "catalog id of the model")
	dir := fs.String("dir", "", "directory that receives the model (default: the user cache directory, the same place as the server)")
	registry := fs.String("registry", "", "mirror registry host that replaces ghcr.io")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	m, err := lookup(*modelID)
	if err != nil {
		return err
	}
	cacheDir := *dir
	if cacheDir == "" {
		if cacheDir, err = modelstore.DefaultCacheDir(); err != nil {
			return err
		}
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	res, err := modelstore.Resolve(ctx, m, modelstore.FetchOptions{CacheDir: cacheDir, Registry: *registry, Client: client, Log: log})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "model:  %s\ndigest: %s\ndir:    %s\n", res.ID, res.Digest, res.Dir); err != nil {
		return fmt.Errorf("write result: %w", err)
	}
	return nil
}
