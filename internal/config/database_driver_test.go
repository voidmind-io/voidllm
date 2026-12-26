package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// A connection address entered as the driver by mistake holds a password, so
// the error must not repeat the value.
func TestLoad_UnknownDatabaseDriverIsNotRepeated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "voidllm.yaml")
	yaml := strings.Replace(minimalValidYAML(), "driver: sqlite", "driver: postgres://u:hunter2@db/voidllm", 1)
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := config.Load(path)
	if err == nil || !strings.Contains(err.Error(), "database.driver") {
		t.Fatalf("Load() error = %v, want a database.driver error", err)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("the error repeats the value: %v", err)
	}
}
