package audit

import (
	"strings"
	"testing"
)

func TestBuildDescriptionFor_MCPServerURLsReducedToOrigin(t *testing.T) {
	t.Parallel()

	got := buildDescriptionFor("mcp_server", []byte(`{"name":"n","url":"https://zzsecret:zzsecret@up.example/zzsecret?k=zzsecret",`+
		`"OAuth_Token_URL":"https://idp.example/zzsecret"}`))
	if strings.Contains(got, "zzsecret") || !strings.Contains(got, `"https://up.example"`) || !strings.Contains(got, `"https://idp.example"`) {
		t.Errorf("description = %s", got)
	}
	if got := buildDescriptionFor("mcp_server", []byte(`{"url":"zzsecret"}`)); got != `{"url":"[REDACTED]"}` {
		t.Errorf("unparsable url: %s", got)
	}
}
