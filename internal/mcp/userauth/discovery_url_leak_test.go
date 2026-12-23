package userauth_test

import (
	"context"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/mcp/userauth"
)

// The discovery error is returned to the client as is, so it must not quote the
// server URL.
func TestDiscover_ErrorCarriesNoURL(t *testing.T) {
	t.Parallel()

	svc := userauth.NewService(userauth.Config{PublicURL: "https://llm.example.com"})
	for _, raw := range []string{
		"https://zzsecret:zzsecret@127.0.0.1:1/zzsecret?k=zzsecret",
		"https://127.0.0.1:1/zzsecret?k=zzsecret",
		"https://127.0.0.1:1/%zz/zzsecret",
		"http://127.0.0.1:1/zzsecret",
	} {
		_, err := svc.Discover(context.Background(), raw)
		if err == nil || strings.Contains(err.Error(), "zzsecret") {
			t.Errorf("Discover(%q) error = %v", raw, err)
		}
	}
}
