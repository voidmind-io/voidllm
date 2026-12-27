package chart_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// chartWithNotes returns a copy of the chart that renders NOTES.txt as a
// manifest too, because helm template skips the file.
func chartWithNotes(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "voidllm")
	if err := os.CopyFS(dir, os.DirFS("voidllm")); err != nil {
		t.Fatal(err)
	}
	notes, err := os.ReadFile(filepath.Join(dir, "templates", "NOTES.txt"))
	if err != nil {
		t.Fatal(err)
	}
	wrapper := `{{- define "test.notes" -}}` + "\n" + string(notes) + "\n{{- end }}\n" +
		"kind: Notes\nnotes: |\n" + `{{ include "test.notes" . | indent 2 }}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "templates", "zz-notes.yaml"), []byte(wrapper), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A boolean given as a string (--set-string, or quotes) counts by its word, so
// "false" is off everywhere a template tests it, except where that would lose
// the database: there it stops the render.
func TestBooleansGivenAsStrings(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	chart := chartWithNotes(t)

	const (
		redisURL = "config.redis.url=redis://r:6379"
		replicas = "replicaCount=2"
	)
	cases := []struct {
		path string
		with []string
		// stops marks a value for which the string "false" stops the render,
		// because reading it as off would lose the database.
		stops bool
	}{
		{path: "allowPerInstanceLimits", with: []string{replicas}},
		{path: "serviceAccount.create"},
		{path: "config.server.admin.tls.enabled", with: []string{"config.server.admin.port=8443"}},
		{path: "config.redis.urlFromSecret", with: []string{"secrets.existingSecret=mine"}},
		{path: "config.settings.audit.enabled"},
		{path: "config.settings.circuitBreaker.enabled"},
		{path: "config.settings.otel.enabled"},
		{path: "config.settings.sso.enabled"},
		{path: "config.settings.sso.allowMissingEmailVerified", with: []string{"config.settings.sso.enabled=true"}},
		{path: "postgresql.enabled", with: []string{"postgresql.auth.password=p"}, stops: true},
		{path: "postgresql.enabled", with: []string{"postgresql.auth.password=p", "networkPolicy.enabled=true"}, stops: true},
		{path: "redis.enabled"},
		{path: "redis.enabled", with: []string{"networkPolicy.enabled=true"}},
		{path: "redis.auth.enabled", with: []string{"redis.enabled=true", "redis.auth.password=p"}},
		{path: "ingress.enabled"},
		{path: "istio.enabled"},
		{path: "migrations.hook.enabled"},
		{path: "networkPolicy.enabled"},
		{path: "networkPolicy.egress.https.enabled", with: []string{"networkPolicy.enabled=true"}},
		{path: "networkPolicy.egress.https.enabled", with: []string{
			"networkPolicy.enabled=true", remote, nerSet, "pii.ner.remote.url=https://ner.example.com",
		}},
		{path: "persistence.enabled", stops: true},
		{path: "startupProbe.enabled"},
		{path: "podDisruptionBudget.enabled", with: []string{replicas, redisURL}},
		{path: "autoscaling.enabled", with: []string{redisURL}},
		{path: "autoscaling.enabled"},
		{path: "pii.ner.sidecar.persistence.enabled", with: []string{sidecar, nerSet}},
		{path: "pii.ner.sidecar.persistence.enabled", with: []string{sidecar, nerSet, replicas, redisURL}},
	}

	// run returns the manifests and notes, or the error message of helm.
	run := func(with []string, flag, set string) string {
		args := []string{"template", "rel", chart, "--set", "secrets.adminKey=a", "--set", "secrets.encryptionKey=b"}
		for _, s := range with {
			args = append(args, "--set", s)
		}
		var stdout, stderr strings.Builder
		cmd := exec.Command(helm, append(args, flag, set)...)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			return "error: " + stderr.String()
		}
		return stdout.String()
	}

	for _, c := range cases {
		t.Run(strings.Join(append([]string{c.path}, c.with...), " "), func(t *testing.T) {
			t.Parallel()
			on := run(c.with, "--set", c.path+"=true")
			off := run(c.with, "--set", c.path+"=false")
			if on == off {
				t.Fatalf("%s changes nothing here, so the case proves nothing", c.path)
			}
			want := map[string]string{"true": on, "false": off, "False": off}
			if c.stops {
				delete(want, "false")
				delete(want, "False")
				for _, value := range []string{"false", "False"} {
					got := run(c.with, "--set-string", c.path+"="+value)
					if !strings.HasPrefix(got, "error: ") || !strings.Contains(got, c.path+` is the string "false"`) {
						t.Errorf("%q as a string does not stop the render:\n%s", value, got)
					}
				}
			}
			for value, want := range want {
				if got := run(c.with, "--set-string", c.path+"="+value); got != want {
					t.Errorf("%q as a string does not render like the boolean:\n%s", value, got)
				}
			}
		})
	}
}
