package app

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/config"
)

// TestStartUpdateChecker verifies that the update checker is only started for
// release builds with settings.update_check enabled, and that disabling it
// logs exactly one "update check disabled" line.
func TestStartUpdateChecker(t *testing.T) {
	off, on := false, true
	tests := []struct {
		name         string
		version      string
		updateCheck  *bool
		wantStarted  bool
		wantLogLines int
	}{
		{"release unset", "1.2.3", nil, true, 0},
		{"release enabled", "1.2.3", &on, true, 0},
		{"release disabled", "1.2.3", &off, false, 1},
		{"dev build", "dev", nil, false, 0},
		{"dev build disabled", "dev", &off, false, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			a := &Application{
				cfg:          &config.Config{Settings: config.SettingsConfig{UpdateCheck: tc.updateCheck}},
				log:          slog.New(slog.NewTextHandler(&buf, nil)),
				adminHandler: &admin.Handler{},
			}
			a.startUpdateChecker(tc.version)
			for _, stop := range a.stopFuncs {
				stop()
			}
			if started := len(a.stopFuncs) == 1; started != tc.wantStarted {
				t.Errorf("checker started = %v, want %v", started, tc.wantStarted)
			}
			if wired := a.adminHandler.UpdateChecker != nil; wired != tc.wantStarted {
				t.Errorf("handler checker wired = %v, want %v", wired, tc.wantStarted)
			}
			if got := strings.Count(buf.String(), "update check disabled"); got != tc.wantLogLines {
				t.Errorf("disabled log lines = %d, want %d", got, tc.wantLogLines)
			}
		})
	}
}

// TestWarnGuardedDestinationsDirect verifies the startup warning appears only
// when a proxy variable is set and the opt-in is off.
func TestWarnGuardedDestinationsDirect(t *testing.T) {
	tests := []struct {
		name     string
		env      map[string]string
		guarded  bool
		wantWarn bool
	}{
		{"no proxy", nil, false, false},
		{"https proxy", map[string]string{"HTTPS_PROXY": "http://proxy.example:3128"}, false, true},
		{"lower-case http proxy", map[string]string{"http_proxy": "http://proxy.example:3128"}, false, true},
		{"opt-in on", map[string]string{"HTTPS_PROXY": "http://proxy.example:3128"}, true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, name := range proxyEnvVars {
				t.Setenv(name, tc.env[name])
			}
			var buf bytes.Buffer
			warnGuardedDestinationsDirect(slog.New(slog.NewTextHandler(&buf, nil)), tc.guarded)
			got := strings.Count(buf.String(), "connect directly")
			if want := map[bool]int{true: 1, false: 0}[tc.wantWarn]; got != want {
				t.Errorf("warning lines = %d, want %d", got, want)
			}
		})
	}
}
