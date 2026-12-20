package pii

import (
	"strings"
	"testing"
)

// realisticFilter returns a filter with the production detector set.
func realisticFilter(t *testing.T) *Filter {
	t.Helper()
	rules, err := NewRulesDetector(RulesOptions{Checksums: true, GermanIDs: true, IPAddresses: true})
	if err != nil {
		t.Fatalf("NewRulesDetector: %v", err)
	}
	names, err := NewNameDetector(nil)
	if err != nil {
		t.Fatalf("NewNameDetector: %v", err)
	}
	return NewEngine(testSecret, []Detector{rules, names}).NewFilter(testOrgID)
}

// developerNumbers are number literals that appear in everyday tool inputs and
// outputs. None of them may be rejected.
var developerNumbers = map[string]string{
	"github repo id":         "123456789",
	"github user id":         "1234567",
	"github node databaseId": "1234567890",
	"github run id":          "12345678901",
	"db bigint id":           "9007199254740991",
	"slack snowflake":        "1234567890123456789",
	"discord snowflake":      "175928847299117063",
	"unix seconds":           "1735000000",
	"unix millis":            "1735000000000",
	"unix micros":            "1735000000000000",
	"unix nanos":             "1735000000000000000",
	"order number":           "20241231001",
	"port":                   "8080",
	"bytes":                  "1073741824",
	"bytes large":            "10737418240",
	"duration ns":            "3600000000000",
	"duration ns small":      "1500000000",
	"pid":                    "4194304",
	"epoch float":            "1735000000.123456",
	"exponent":               "1.5e10",
	"negative id":            "-1234567890123",
	"build number":           "202412310915",
	"tweet id":               "1869420352938172416",
	"zip plus phone-like":    "4915112345679",
}

func TestAnonymizeNative_RealisticNumbersPass(t *testing.T) {
	t.Parallel()
	for name, n := range developerNumbers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bodies := map[string]string{
				"tool_use input": `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"x","input":{"id":` + n + `,"list":[` + n + `]}}]}]}`,
				"tool output":    `{"model":"m","input":[{"type":"function_call_output","call_id":"c","output":` + nativeJSONString(t, `{"id": `+n+`, "node": {"databaseId": `+n+`}}`) + `}]}`,
				"tool_result":    `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":` + nativeJSONString(t, `[{"id":`+n+`}]`) + `}]}]}`,
				"metadata":       `{"model":"m","messages":[],"metadata":{"n":` + n + `}}`,
			}
			for kind, body := range bodies {
				format := NativeMessages
				if strings.Contains(body, "function_call_output") {
					format = NativeResponses
				}
				if _, err := realisticFilter(t).AnonymizeNative(format, []byte(body)); err != nil {
					t.Errorf("%s: %v", kind, err)
				}
			}
		})
	}
}

func TestAnonymizeNative_RealisticThinkingPasses(t *testing.T) {
	t.Parallel()
	texts := []string{
		"The commit is from 2026-03-19 and the build finished at 14:32:07.",
		"Upgrade from v1.2.3 to v2.0.0-rc.1, node 22.11.0, go 1.23.4.",
		"Meeting at 09:30 on 19.03.2026, version 3.14.159.",
		"Run `go test ./...` in /home/user/project and check port 8080 and 3000.",
		"Timestamp 1735000000 equals 2024-12-24, size 1073741824 bytes.",
		"Commit 3f2a9c1b7e4d and issue #12345 in repo org/name, PR 20241231.",
		"Call the function with id 1234567890 and retry after 30 seconds.",
		"IP 192.168.0.1 is the router; docs at https://example.com/docs.",
	}
	for i, text := range texts {
		body := `{"model":"m","messages":[{"role":"user","content":"Continue"},{"role":"assistant","content":[{"type":"thinking","thinking":` + nativeJSONString(t, text) + `,"signature":"sig"}]}]}`
		if _, err := realisticFilter(t).AnonymizeNative(NativeMessages, []byte(body)); err != nil {
			t.Errorf("thinking %d %q: %v", i, text, err)
		}
		resp := `{"model":"m","input":[{"role":"user","content":"Continue"},{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":` + nativeJSONString(t, text) + `}]}]}`
		if _, err := realisticFilter(t).AnonymizeNative(NativeResponses, []byte(resp)); err != nil {
			t.Errorf("reasoning %d %q: %v", i, text, err)
		}
	}
}

func TestAnonymizeNative_RealisticSensitiveNumbersStillRejected(t *testing.T) {
	t.Parallel()
	bad := []struct{ name, key, n string }{
		{"valid card", "card_number", "4111111111111111"},
		{"valid card long", "cc", "5500005555555559"},
		{"card under a neutral key", "value", "4111111111111111"},
		{"tax id under a tax key", "steuer_id", "86095742719"},
	}
	for _, tt := range bad {
		body := `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"pay","input":{"` + tt.key + `":` + tt.n + `}}]}]}`
		if _, err := realisticFilter(t).AnonymizeNative(NativeMessages, []byte(body)); err == nil {
			t.Errorf("%s: want rejection", tt.name)
		}
	}
	// The same tax id shaped number under a neutral key is an id, not a tax id.
	body := `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"x","input":{"order":86095742719}}]}]}`
	if _, err := realisticFilter(t).AnonymizeNative(NativeMessages, []byte(body)); err != nil {
		t.Errorf("neutral key: %v", err)
	}
}
