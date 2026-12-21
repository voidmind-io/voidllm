package ci

import (
	"os/exec"
	"testing"
)

func TestReleaseTag(t *testing.T) {
	script := mustAbs(t, "../../scripts/check-release-tag.sh")
	for tag, ok := range map[string]bool{
		"v0.0.40":            true,
		"v1.2.3":             true,
		"v0.0.40-beta.1":     true,
		"v0.0.40-rc1":        true,
		"v0.0.40-ner.1":      true,
		"v0.0.40-ner":        false,
		"v0.0.40-beta.1-ner": false,
		"vner":               false,
		"v1.2":               false,
		"v01.2.3":            false,
		"1.2.3":              false,
		"v1.2.3+build":       false,
		"v1.2.3-":            false,
		"v1.2.3-beta..1":     false,
		"":                   false,
	} {
		err := exec.Command("bash", script, tag).Run()
		if (err == nil) != ok {
			t.Errorf("tag %q: accepted=%v, want %v", tag, err == nil, ok)
		}
	}
}
