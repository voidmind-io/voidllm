// Command fakehelper is a stand-in for voidllm-ner used by the tests of the
// NER integration. It speaks the /v1/detect contract on a Unix socket and is
// steered by files in its model directory:
//
//	mode    ok (default), slow:<duration>, slowready:<duration>, hang, crash, stuck, invalid:<kind>, status500, down, noready, busy
//	names   lines "LABEL<TAB>value<TAB>score" that are reported as spans
//	sha     the model SHA-256 to report (default: 64 times "ab")
//	starts  one line is appended for every start
//	calls   one line "<texts>" is appended for every detect request
//
// It exists only for tests and holds no logic of the real helper.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

type detectRequest struct {
	Texts    []string `json:"texts"`
	Labels   []string `json:"labels"`
	MinScore float64  `json:"min_score"`
}

type span struct {
	Index int     `json:"index"`
	Start int     `json:"start"`
	End   int     `json:"end"`
	Type  string  `json:"type"`
	Score float64 `json:"score"`
}

type entry struct {
	label, value string
	score        float64
}

func main() {
	var sock, tokenFile, modelDir string
	var ignored string
	var ignoredInt int
	flag.StringVar(&sock, "socket", "", "")
	flag.StringVar(&tokenFile, "token-file", "", "")
	flag.StringVar(&modelDir, "model-dir", "", "")
	flag.StringVar(&ignored, "kind", "", "")
	flag.StringVar(&ignored, "expect-model-sha", "", "")
	flag.StringVar(&ignored, "onnx", "", "")
	flag.StringVar(&ignored, "ort-dir", "", "")
	flag.IntVar(&ignoredInt, "workers", 0, "")
	flag.IntVar(&ignoredInt, "threads", 0, "")
	flag.IntVar(&ignoredInt, "parent-pid", 0, "")
	flag.Parse()

	appendLine(filepath.Join(modelDir, "starts"), "start")
	_ = os.WriteFile(filepath.Join(modelDir, "env"), []byte(strings.Join(os.Environ(), "\n")), 0o600)
	appendLine(filepath.Join(modelDir, "args"), strings.Join(os.Args[1:], " "))
	if st, err := os.Stat(filepath.Dir(sock)); err == nil {
		appendLine(filepath.Join(modelDir, "dirmode"), fmt.Sprintf("%o", st.Mode().Perm()))
	}
	if st, err := os.Stat(tokenFile); err == nil {
		appendLine(filepath.Join(modelDir, "tokenmode"), fmt.Sprintf("%o", st.Mode().Perm()))
	}
	appendLine(filepath.Join(modelDir, "pgid"), fmt.Sprintf("%d %d", syscall.Getpgrp(), os.Getpid()))
	if mode(modelDir) == "down" {
		fmt.Fprintln(os.Stderr, `{"level":"ERROR","msg":"voidllm-ner failed","error":"open model: no .onnx file found in model directory"}`)
		os.Exit(1)
	}
	tokenRaw, err := os.ReadFile(tokenFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, `{"level":"ERROR","msg":"voidllm-ner failed","error":"token file unreadable"}`)
		os.Exit(1)
	}
	token := strings.TrimSpace(string(tokenRaw))

	if mode(modelDir) == "noready" {
		time.Sleep(time.Hour)
		return
	}

	ln, err := net.Listen("unix", sock)
	if err != nil {
		fmt.Fprintln(os.Stderr, `{"level":"ERROR","msg":"voidllm-ner failed","error":"listen failed"}`)
		os.Exit(1)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if mode(modelDir) == "hang" {
			time.Sleep(time.Hour)
		}
		if d, ok := strings.CutPrefix(mode(modelDir), "slowready:"); ok {
			delay, _ := time.ParseDuration(d)
			time.Sleep(delay)
		}
		sha := modelSHA(modelDir)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ready", "model": "fake@sha256:" + sha, "sha256": sha, "labels": supportedLabels(modelDir)})
	})
	mux.HandleFunc("POST /v1/detect", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		var req detectRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid_json"}`, http.StatusBadRequest)
			return
		}
		appendLine(filepath.Join(modelDir, "calls"), fmt.Sprint(len(req.Texts)))
		m := mode(modelDir)
		switch {
		case m == "hang":
			time.Sleep(time.Hour)
		case m == "crash":
			if _, err := os.Stat(filepath.Join(modelDir, "crashed")); err != nil {
				_ = os.WriteFile(filepath.Join(modelDir, "crashed"), nil, 0o600)
				os.Exit(2)
			}
		case m == "stuck":
			// Once: what the real helper writes when its model hangs.
			if _, err := os.Stat(filepath.Join(modelDir, "crashed")); err != nil {
				_ = os.WriteFile(filepath.Join(modelDir, "crashed"), nil, 0o600)
				fmt.Fprintln(os.Stderr, `{"level":"ERROR","msg":"voidllm-ner failed","error":"inference_stuck","run_ms":61000,"limit_ms":60000}`)
				os.Exit(1)
			}
		case strings.HasPrefix(m, "slow:"):
			d, _ := time.ParseDuration(strings.TrimPrefix(m, "slow:"))
			time.Sleep(d)
		case m == "invalid:json":
			_, _ = w.Write([]byte("not json"))
			return
		case m == "busy":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"busy"}`))
			return
		case m == "status500":
			http.Error(w, `{"error":"internal_error"}`, http.StatusInternalServerError)
			return
		}
		spans := findSpans(modelDir, req.Texts)
		spans = corrupt(m, spans, req.Texts)
		if spans == nil {
			spans = []span{}
		}
		model := "fake@sha256:" + modelSHA(modelDir)
		if m == "invalid:model" {
			model = "fake@sha256:" + strings.Repeat("00", 32)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": model, "spans": spans})
	})
	srv := &http.Server{Handler: mux}
	fmt.Printf("ready %s\n", modelSHA(modelDir))
	_ = srv.Serve(ln)
}

func mode(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "mode"))
	if err != nil {
		return "ok"
	}
	return strings.TrimSpace(string(b))
}

func modelSHA(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "sha"))
	if err != nil {
		return strings.Repeat("ab", 32)
	}
	return strings.TrimSpace(string(b))
}

func appendLine(path, line string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line + "\n")
	_ = f.Close()
}

func loadEntries(dir string) []entry {
	b, err := os.ReadFile(filepath.Join(dir, "names"))
	if err != nil {
		return nil
	}
	var out []entry
	for _, line := range strings.Split(string(b), "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		score := 0.95
		if len(parts) > 2 {
			_, _ = fmt.Sscanf(parts[2], "%f", &score)
		}
		out = append(out, entry{label: parts[0], value: parts[1], score: score})
	}
	return out
}

// findSpans reports every occurrence of every configured value.
func findSpans(dir string, texts []string) []span {
	entries := loadEntries(dir)
	var out []span
	for i, t := range texts {
		for _, e := range entries {
			from := 0
			for {
				at := strings.Index(t[from:], e.value)
				if at < 0 {
					break
				}
				start := from + at
				out = append(out, span{Index: i, Start: start, End: start + len(e.value), Type: e.label, Score: e.score})
				from = start + len(e.value)
			}
		}
	}
	return out
}

// corrupt turns valid spans into spans that violate the contract in the way
// the mode asks for.
func corrupt(m string, spans []span, texts []string) []span {
	kind, ok := strings.CutPrefix(m, "invalid:")
	if !ok || len(texts) == 0 {
		return spans
	}
	bad := span{Index: 0, Start: 0, End: 1, Type: "PERSON", Score: 0.9}
	switch kind {
	case "index":
		bad.Index = len(texts)
	case "negindex":
		bad.Index = -1
	case "range":
		bad.End = len(texts[0]) + 5
	case "empty":
		bad.End = 0
	case "rune":
		// Needs a text with a multi-byte character at the start.
		if len(texts[0]) > 0 && utf8.RuneLen([]rune(texts[0])[0]) > 1 {
			bad.End = 1
		} else {
			bad.End = len(texts[0]) + 5
		}
	case "label":
		bad.Type = "SECRET"
	case "score":
		bad.Score = 1.5
	case "lowscore":
		bad.Score = 0.01
	case "toomany":
		for i := 0; i < 2100; i++ {
			spans = append(spans, bad)
		}
		return spans
	default:
		return spans
	}
	return append(spans, bad)
}

// supportedLabels returns the labels the fake model supports: the content of
// the labels file (comma separated), or all four contract labels.
func supportedLabels(dir string) []string {
	b, err := os.ReadFile(filepath.Join(dir, "labels"))
	if err != nil {
		return []string{"ADDRESS", "LOCATION", "ORG", "PERSON"}
	}
	return strings.Split(strings.TrimSpace(string(b)), ",")
}
