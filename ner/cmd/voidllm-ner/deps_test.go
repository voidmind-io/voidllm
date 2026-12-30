package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// TestOnlyLeafPackagesOfVoidLLM fails when the helper starts to link more of
// VoidLLM than the license check and the model store. The helper sees request
// text; what else is in the program matters.
func TestOnlyLeafPackagesOfVoidLLM(t *testing.T) {
	const module = "github.com/voidmind-io/voidllm/"
	allowed := []string{
		module + "internal/license",
		module + "internal/pii/ner/modelstore",
		module + "internal/recovery",
		module + "internal/storedtime",
		module + "internal/transporterr",
	}
	for _, args := range [][]string{{"-tags", "ORT"}, nil} {
		cmd := exec.Command("go", append(append([]string{"list", "-deps"}, args...), ".")...)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=1")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list: %v", err)
		}
		linked := 0
		for _, dep := range strings.Fields(string(out)) {
			if !strings.HasPrefix(dep, module) || strings.HasPrefix(dep, module+"ner/") {
				continue
			}
			linked++
			if !slices.Contains(allowed, dep) {
				t.Errorf("the helper links %s, which is not on the allow list", dep)
			}
		}
		if linked == 0 {
			t.Error("no VoidLLM package found, the check does not look at the right thing")
		}
	}
}
