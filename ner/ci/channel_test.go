package ci

import (
	"os/exec"
	"strings"
	"testing"
)

func TestReleaseChannel(t *testing.T) {
	script := mustAbs(t, "../../scripts/release-channel.sh")
	for version, want := range map[string]string{
		"1.0.0":         "",
		"1.0.0-alpha.1": "alpha",
		"1.0.0-beta.2":  "beta",
		"1.0.0-rc.1":    "rc",
		"1.0.0-dev.3":   "",
		"0.0.39-beta.5": "beta",
	} {
		out, err := exec.Command("bash", script, version).Output()
		if err != nil {
			t.Errorf("version %q: %v", version, err)
			continue
		}
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("version %q: channel %q, want %q", version, got, want)
		}
	}
}
