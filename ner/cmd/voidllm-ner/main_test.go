package main

import (
	"os"
	"testing"
)

func TestParseFlags(t *testing.T) {
	o, err := parseFlags([]string{"-socket", "/run/ner/s.sock", "-model-dir", "/models/m", "-workers", "2", "-threads", "3"})
	if err != nil {
		t.Fatal(err)
	}
	if o.cfg.Workers != 2 || o.cfg.Threads != 3 || o.maxInflight != 8 || o.workdir != "/" || o.cfg.Kind != "tokcls" {
		t.Fatalf("options = %+v", o)
	}
	for name, args := range map[string][]string{
		"no socket":    {"-model-dir", "/m"},
		"no model":     {"-socket", "/s"},
		"relative dir": {"-socket", "/s", "-model-dir", "/m", "-workdir", "tmp"},
		"overlap one":  {"-socket", "/s", "-model-dir", "/m", "-overlap-tokens", "1"},
		"extra arg":    {"-socket", "/s", "-model-dir", "/m", "x"},
		"unknown flag": {"-socket", "/s", "-model-dir", "/m", "-tcp", ":80"},
	} {
		if _, err := parseFlags(args); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestParentPIDFlag(t *testing.T) {
	o, err := parseFlags([]string{"-socket", "/s", "-model-dir", "/m", "-parent-pid", "4321"})
	if err != nil || o.parentPID != 4321 {
		t.Fatalf("parentPID = %d, %v", o.parentPID, err)
	}
	if got := expectedParent(4321); got != 4321 {
		t.Errorf("expectedParent(4321) = %d", got)
	}
	if got := expectedParent(0); got != os.Getppid() {
		t.Errorf("expectedParent(0) = %d, want the parent at start %d", got, os.Getppid())
	}
}

func TestCheckRuntimeFlag(t *testing.T) {
	o, err := parseFlags([]string{"-check-runtime", "-ort-dir", "/ort"})
	if err != nil {
		t.Fatal(err)
	}
	if !o.checkRuntime || o.cfg.ORTDir != "/ort" {
		t.Fatalf("options = %+v", o)
	}
	o, err = parseFlags([]string{"-socket", "/s", "-model-dir", "/m"})
	if err != nil {
		t.Fatal(err)
	}
	if o.cfg.ORTDir != defaultORTDir {
		t.Errorf("ort dir = %q, want the compiled-in default %q", o.cfg.ORTDir, defaultORTDir)
	}
}
