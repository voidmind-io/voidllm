package sanitize

import "net/url"

// URL reduces a configured URL to its scheme, host and port, so that it is safe
// to include in logs and trace spans: user info, path, query and fragment can
// all carry a credential. It returns an empty string when raw cannot be parsed
// or has no scheme or host.
func URL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
}
