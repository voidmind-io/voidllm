// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license_test

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// TestDependencyAllowList fails when this package gains a dependency outside
// the standard library that is not listed here. The voidllm-ner helper links
// this package, so a new entry also ends up in that program.
func TestDependencyAllowList(t *testing.T) {
	t.Parallel()
	allowed := []string{
		"github.com/golang-jwt/jwt/v5",
		"github.com/google/uuid",
		"github.com/voidmind-io/voidllm/internal/license",
		"github.com/voidmind-io/voidllm/internal/recovery",
		"github.com/voidmind-io/voidllm/internal/storedtime",
		"github.com/voidmind-io/voidllm/internal/transporterr",
	}
	for _, goos := range []string{"linux", "darwin", "windows"} {
		cmd := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
		cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list for %s: %v", goos, err)
		}
		for _, dep := range strings.Fields(string(out)) {
			if !slices.Contains(allowed, dep) {
				t.Errorf("%s: dependency %s is not on the allow list", goos, dep)
			}
		}
	}
}
