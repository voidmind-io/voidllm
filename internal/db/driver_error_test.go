package db_test

import (
	"context"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
)

func TestOpen_UnknownDriverIsNotRepeated(t *testing.T) {
	t.Parallel()
	_, err := db.Open(context.Background(), config.DatabaseConfig{Driver: "postgres://u:hunter2@db/voidllm"})
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("Open() error = %v, want an error without the value", err)
	}
}
