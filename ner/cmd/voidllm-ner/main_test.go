package main

import "testing"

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
