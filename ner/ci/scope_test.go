package ci

import (
	"os/exec"
	"testing"
)

func TestReleaseScope(t *testing.T) {
	script := mustAbs(t, "../../scripts/release-scope.sh")
	const (
		reduced = "alpha=true\nner_platforms=linux/amd64\n"
		full    = "alpha=false\nner_platforms=linux/amd64,linux/arm64\n"
	)
	for version, want := range map[string]string{
		"1.0.0-alpha.1":       reduced,
		"1.0.0-alpha.10":      reduced,
		"1.0.0-alpha":         reduced,
		"1.0.0-alpha.1.extra": reduced,
		"1.0.0":               full,
		"1.0.0-beta.2":        full,
		"1.0.0-rc.1":          full,
		"1.0.0-dev.3":         full,
		"1.0.0-alpha1":        full,
		"1.0.0-alpha-2":       full,
		"1.0.0-Alpha.1":       full,
		"1.0.0-rc.alpha":      full,
		"alpha":               full,
		"":                    full,
	} {
		out, err := exec.Command("bash", script, version).Output()
		if err != nil {
			t.Errorf("version %q: %v", version, err)
			continue
		}
		if got := string(out); got != want {
			t.Errorf("version %q: scope %q, want %q", version, got, want)
		}
	}
}
