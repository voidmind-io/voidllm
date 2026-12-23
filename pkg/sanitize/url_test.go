package sanitize

import "testing"

func TestURL(t *testing.T) {
	t.Parallel()

	for raw, want := range map[string]string{
		"https://user:zzsecret@up.example:8443/zzsecret/v1?k=zzsecret#zzsecret": "https://up.example:8443",
		"http://[::1]:8080/v1":       "http://[::1]:8080",
		"https://up.example":         "https://up.example",
		"https://user:zzsecret@[::1": "",
		"https:zzsecret":             "",
		"up.example/zzsecret":        "",
		"":                           "",
	} {
		if got := URL(raw); got != want {
			t.Errorf("URL(%q) = %q, want %q", raw, got, want)
		}
	}
}
