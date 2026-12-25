package config_test

import (
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestLoad_ShippedExample loads voidllm.yaml.example through the real loader,
// so that the file people copy to get started stays valid.
func TestLoad_ShippedExample(t *testing.T) {
	for _, name := range []string{
		"VLLM_LARGE_KEY", "VLLM_SMALL_KEY", "ANTHROPIC_KEY", "AZURE_OPENAI_KEY",
		"OPENAI_KEY", "AZURE_EAST_KEY", "AZURE_WEST_KEY",
	} {
		t.Setenv(name, "example-upstream-key")
	}
	t.Setenv("VOIDLLM_ADMIN_KEY", "example-admin-key-0123456789abcdef")
	t.Setenv("VOIDLLM_ENCRYPTION_KEY", "example-encryption-key-0123456789")
	t.Setenv("VOIDLLM_LICENSE", "")

	if _, _, err := config.Load("../../voidllm.yaml.example"); err != nil {
		t.Fatalf("load voidllm.yaml.example: %v", err)
	}
}
