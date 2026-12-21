package config

import "testing"

func TestInterpolateEnvExported(t *testing.T) {
	t.Setenv("CFG_SET", "a")
	t.Setenv("CFG_EMPTY", "")
	got := string(InterpolateEnv([]byte("${CFG_SET} ${CFG_EMPTY:-b} ${CFG_EMPTY}|")))
	if got != "a b |" {
		t.Errorf("got %q", got)
	}
}
