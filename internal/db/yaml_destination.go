package db

import (
	"context"
	"errors"
	"log/slog"

	"github.com/voidmind-io/voidllm/internal/provider"
)

// yamlUpdateAttempts bounds how often the YAML sync reads a row again after a
// concurrent change before it gives up.
const yamlUpdateAttempts = 5

// storedDestination is what the YAML sync reads of a model or deployment before
// it writes the destination of an entry that has no API key of its own.
type storedDestination struct {
	provider string
	baseURL  string
	region   string
	hasKey   bool
}

// writeWithoutYAMLKey applies a voidllm.yaml entry that has no api_key to an
// existing row. A stored key belongs to the destination it was entered for, so
// write is told to remove it when next differs from the destination read
// returns. The guard passed to write keeps a concurrent change, for example by
// another instance, from being combined with that decision: the row is then
// read and compared again. removed reports whether a stored key was removed.
func writeWithoutYAMLKey(
	ctx context.Context,
	next provider.Destination,
	read func(ctx context.Context) (storedDestination, error),
	write func(ctx context.Context, clearKey bool, guard *DestinationGuard) error,
) (removed bool, err error) {
	for attempt := 1; ; attempt++ {
		row, err := read(ctx)
		if err != nil {
			return false, err
		}
		moved := provider.NewDestination(row.provider, row.baseURL, row.region) != next
		err = write(ctx, moved, &DestinationGuard{
			Provider: row.provider,
			BaseURL:  row.baseURL,
			Region:   row.region,
			// A key added since the read must be seen, so that its removal
			// is reported.
			NoAPIKey: moved && !row.hasKey,
		})
		if errors.Is(err, ErrDestinationChanged) && attempt < yamlUpdateAttempts {
			continue
		}
		if err != nil {
			return false, err
		}
		return moved && row.hasKey, nil
	}
}

// warnKeyRemoved reports that the YAML sync removed a stored upstream API key.
// attrs name the affected entry.
func warnKeyRemoved(ctx context.Context, log *slog.Logger, attrs ...slog.Attr) {
	log.LogAttrs(ctx, slog.LevelWarn,
		"removed the stored upstream API key because voidllm.yaml points to another provider or server; a new API key is needed",
		attrs...)
}
