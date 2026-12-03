// Command gen downloads the models.dev v2 price data and writes the reduced
// catalog embedded into VoidLLM. Run it before a release:
//
//	go run ./internal/pricing/gen -out internal/pricing/catalog.json
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"github.com/voidmind-io/voidllm/internal/pricing"
)

// now returns the current time; tests replace it.
var now = time.Now

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("gen", flag.ContinueOnError)
	out := fs.String("out", "internal/pricing/catalog.json", "output file")
	base := fs.String("base-url", pricing.DefaultBaseURL, "models.dev v2 base URL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	client := pricing.NewClient(*base, "VoidLLM", nil)
	cat, _, err := client.Build(ctx, nil, "", now())
	if err != nil {
		return fmt.Errorf("build catalog: %w", err)
	}
	data, err := cat.Marshal()
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", *out, err)
	}

	counts := cat.ProviderCounts()
	names := make([]string, 0, len(counts))
	for n := range counts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(stdout, "%-10s %d\n", n, counts[n])
	}
	fmt.Fprintf(stdout, "snapshot %s, %d entries, %d bytes\n", cat.SnapshotDate, cat.Entries(), len(data))
	return nil
}
