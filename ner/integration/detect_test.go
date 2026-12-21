//go:build cgo && ORT

package integration

import (
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

func TestDetectDistil(t *testing.T) {
	h := start(t, distil(t), nil)
	texts := []string{
		"Sehr geehrte Frau Schwarzkopf aus München, ich bin Anna Müller.",
		"John Smith moved from Boston to Berlin last year.",
		"山田太郎さんは東京に住んでいます",
		"Grüße aus Zürich von Jürgen Käßmann",
		"",
		"   ",
	}
	found := h.detect(texts, []string{"PERSON", "LOCATION", "ORG"}, 0.5)
	for _, c := range []struct {
		index int
		typ   string
		want  string
	}{
		{0, "PERSON", "Schwarzkopf"}, {0, "LOCATION", "München"}, {0, "PERSON", "Anna Müller"},
		{1, "PERSON", "John Smith"}, {1, "LOCATION", "Boston"}, {1, "LOCATION", "Berlin"},
		{2, "PERSON", "山田太郎"}, {2, "LOCATION", "東京"},
		{3, "LOCATION", "Zürich"}, {3, "PERSON", "Jürgen Käßmann"},
	} {
		if !covers(texts, found, c.index, c.typ, c.want) {
			t.Errorf("text %d: no %s span covering %q in %+v", c.index, c.typ, c.want, found)
		}
	}
	for _, sp := range found {
		if sp.Index > 3 {
			t.Errorf("span in blank text: %+v", sp)
		}
	}
	if len(h.detect(texts, []string{"LOCATION"}, 0.5)) == 0 {
		t.Error("label filter returned nothing")
	}
	for _, sp := range h.detect(texts, []string{"LOCATION"}, 0.5) {
		if sp.Type != "LOCATION" {
			t.Errorf("label filter leaked %s", sp.Type)
		}
	}
	if len(h.detect(texts, nil, 0.9999)) > len(found) {
		t.Error("higher min_score must not add spans")
	}
}

func TestLongTextChunking(t *testing.T) {
	h := start(t, distil(t), nil)
	filler := "Die Abrechnung wurde am Monatsende geprüft und die Unterlagen wurden im Archiv abgelegt, damit spätere Rückfragen beantwortet werden können. "
	names := []string{"Maria Schneider", "Thomas Becker", "Julia Wagner", "Stefan Hoffmann", "Katrin Vogel", "Markus Lehmann", "Sabine Krause", "Peter Neumann"}
	var b strings.Builder
	for i, n := range names {
		for b.Len() < (i+1)*6000 {
			b.WriteString(filler)
		}
		b.WriteString("Ansprechpartner ist " + n + ". ")
	}
	text := b.String()
	if len(text) < 40000 {
		t.Fatalf("test text too short: %d", len(text))
	}
	found := h.detect([]string{text}, []string{"PERSON"}, 0.5)
	hit := 0
	for _, n := range names {
		if covers([]string{text}, found, 0, "PERSON", n) {
			hit++
		} else {
			t.Logf("missed %q", n)
		}
	}
	if hit < len(names)-1 {
		t.Fatalf("found %d of %d planted names across %d bytes", hit, len(names), len(text))
	}
	last := spans.Span{}
	for _, sp := range found {
		if sp.Start < last.End && sp.Type == last.Type {
			t.Fatalf("overlapping same-type spans were not merged: %+v %+v", last, sp)
		}
		last = sp
	}
}

func TestLongUnspacedCJK(t *testing.T) {
	h := start(t, distil(t), nil)
	text := strings.Repeat("今日は天気がいいので公園へ行きました。", 400) + "山田太郎さんは東京に住んでいます" + strings.Repeat("明日は雨が降るでしょう。", 100)
	found := h.detect([]string{text}, []string{"PERSON", "LOCATION"}, 0.5)
	if !covers([]string{text}, found, 0, "LOCATION", "東京") {
		t.Errorf("planted location in unspaced text not found: %d spans", len(found))
	}
}

func TestAuthAndLimitsOverSocket(t *testing.T) {
	h := start(t, distil(t), nil, "-max-texts", "2", "-max-total-bytes", "200")
	for _, auth := range []string{"", "Bearer wrong-token-wrong-token", "Basic " + token} {
		if status, _ := h.post(auth, detectBody{Texts: []string{"a"}}); status != http.StatusUnauthorized {
			t.Errorf("auth %q = %d want 401", auth, status)
		}
	}
	good := "Bearer " + token
	if status, _ := h.post(good, detectBody{Texts: []string{"a", "b", "c"}}); status != http.StatusRequestEntityTooLarge {
		t.Errorf("too many texts = %d", status)
	}
	if status, _ := h.post(good, detectBody{Texts: []string{strings.Repeat("a", 201)}}); status != http.StatusRequestEntityTooLarge {
		t.Errorf("too many bytes = %d", status)
	}
	if status, _ := h.post(good, detectBody{Texts: []string{"a"}, Labels: []string{"EMAIL"}}); status != http.StatusUnprocessableEntity {
		t.Errorf("unsupported label = %d", status)
	}
}

func TestReadyz(t *testing.T) {
	h := start(t, distil(t), nil)
	resp, err := h.client.Get("http://ner/readyz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Logf("close: %v", err)
		}
	}()
	buf := make([]byte, 4096)
	n, _ := resp.Body.Read(buf)
	body := string(buf[:n])
	if resp.StatusCode != 200 || !strings.Contains(body, h.sha) || !strings.Contains(body, `"PERSON"`) {
		t.Fatalf("readyz = %d %s", resp.StatusCode, body)
	}
}

func TestNoContentInLogs(t *testing.T) {
	h := start(t, distil(t), nil)
	marker := "Zebulon Quarkfinger"
	texts := []string{"Mein Name ist " + marker + " und ich wohne in Wolkenkuckucksheim.", "Kontakt: " + marker}
	found := h.detect(texts, nil, 0.1)
	if len(found) == 0 {
		t.Fatal("expected spans")
	}
	h.post("Bearer "+token, detectBody{Texts: []string{"x"}, Labels: []string{"NOPE"}})
	h.post("Bearer wrong-token-wrong-token", detectBody{Texts: texts})
	logs := h.stderr.String()
	for _, secret := range []string{"Zebulon", "Quarkfinger", "Wolkenkuckucksheim", "Mein Name", token} {
		if strings.Contains(logs, secret) {
			t.Fatalf("log output contains %q:\n%s", secret, logs)
		}
	}
	if !strings.Contains(logs, "detect request") {
		t.Fatalf("expected access lines in log:\n%s", logs)
	}
}

func TestHardening(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "canary-secret-value")
	h := start(t, distil(t), nil, "-workdir", "/")
	pid := h.cmd.Process.Pid
	limits, err := os.ReadFile("/proc/" + itoa(pid) + "/limits")
	if err != nil {
		t.Skipf("no /proc: %v", err)
	}
	for _, line := range strings.Split(string(limits), "\n") {
		if strings.HasPrefix(line, "Max core file size") && !strings.Contains(line, "0                    0") {
			t.Errorf("core dumps not disabled: %q", line)
		}
	}
	if env, err := os.ReadFile("/proc/" + itoa(pid) + "/environ"); err == nil && strings.Contains(string(env), "canary-secret-value") {
		t.Error("the helper inherited the parent environment")
	}
	cwd, err := os.Readlink("/proc/" + itoa(pid) + "/cwd")
	if err != nil || cwd != "/" {
		t.Errorf("cwd = %q, %v", cwd, err)
	}
	st, err := os.Stat(h.socket)
	if err != nil || st.Mode().Perm() != 0o600 || st.Mode()&os.ModeSocket == 0 {
		t.Errorf("socket = %v, %v", st, err)
	}
	if tcpSockets(t, pid) != 0 {
		t.Error("the helper holds a TCP or UDP socket")
	}
}

func TestShutdownRemovesSocket(t *testing.T) {
	h := start(t, distil(t), nil)
	if err := h.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := h.cmd.Wait(); err != nil {
		t.Fatalf("graceful shutdown must exit 0: %v", err)
	}
	if _, err := os.Stat(h.socket); !os.IsNotExist(err) {
		t.Fatalf("socket must be removed, stat err = %v", err)
	}
}

func TestDetectGLiNER(t *testing.T) {
	h := start(t, gliner(t), nil)
	texts := []string{
		"Sehr geehrte Frau Schwarzkopf aus München, ich bin Anna Müller.",
		"John Smith lives at 12 Baker Street in London.",
		"山田太郎さんは東京に住んでいます",
	}
	found := h.detect(texts, []string{"PERSON", "LOCATION", "ADDRESS"}, 0.5)
	for _, c := range []struct {
		index int
		typ   string
		want  string
	}{{0, "PERSON", "Schwarzkopf"}, {0, "LOCATION", "München"}, {1, "PERSON", "John Smith"}} {
		if !covers(texts, found, c.index, c.typ, c.want) {
			t.Errorf("text %d: no %s span covering %q in %+v", c.index, c.typ, c.want, found)
		}
	}
	if len(h.detect([]string{strings.Repeat("Anna Müller wohnt in Wien. ", 400)}, []string{"PERSON"}, 0.5)) == 0 {
		t.Error("long text found nothing")
	}
}

func TestSecondHelperRefusesALiveSocket(t *testing.T) {
	m := distil(t)
	h := start(t, m, nil)
	cmd := exec.Command(binary, "-socket", h.socket, "-model-dir", m.dir, "-onnx", m.onnx, "-ort-dir", need(t, "NER_ORT_DIR"),
		"-workers", "1", "-threads", "1")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "VOIDLLM_NER_TOKEN=" + token}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "already listening") {
		t.Fatalf("second helper must refuse to start: %v\n%s", err, out)
	}
	h.detect([]string{"Frau Schwarzkopf"}, nil, 0.5)
	if _, err := os.Stat(h.socket); err != nil {
		t.Fatalf("the first helper's socket is gone: %v", err)
	}
}
