package admin_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// A redirect is not followed, so nothing was verified: the test must not report
// success, and it must not repeat the redirect target, which can hold
// credentials.
func TestTestConnection_Redirect(t *testing.T) {
	t.Parallel()

	for _, status := range []int{
		http.StatusMovedPermanently, http.StatusFound,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	} {
		for _, providerName := range []string{"openai", "gemini"} {
			t.Run(fmt.Sprintf("%s %d", providerName, status), func(t *testing.T) {
				t.Parallel()
				target := newRecordingUpstream(t)
				redirecting := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
					location := strings.Replace(target.URL, "http://", "http://user:hunter2@", 1) + "/?token=hunter2"
					http.Redirect(w, r, location, status)
				})
				env := newStoredKeyEnv(t)

				code, raw := env.post(t, modelTestConnectionURL(), env.admin, map[string]any{
					"provider": providerName, "base_url": redirecting.URL + "/v1",
					"api_key": "sk-typed", "model_name": "some-model",
				})
				if code != http.StatusOK {
					t.Fatalf("status = %d: %s", code, raw)
				}
				want := fmt.Sprintf(`"message":"the address redirects (HTTP %d), which is not followed; enter the final address"`, status)
				if !strings.Contains(raw, `"success":false`) || !strings.Contains(raw, want) {
					t.Errorf("response = %s", raw)
				}
				if strings.Contains(raw, "hunter2") || strings.Contains(env.logs.String(), "hunter2") {
					t.Errorf("redirect target repeated: %s\n%s", raw, env.logs.String())
				}
				if n := len(target.requests()); n != 0 {
					t.Errorf("redirect followed: %d requests reached the target", n)
				}
			})
		}
	}
}
