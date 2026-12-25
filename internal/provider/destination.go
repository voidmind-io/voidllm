package provider

import (
	"net"
	"net/url"
	"strings"
)

// Destination identifies the address a model or deployment talks to, and so the
// address a stored upstream API key is sent to. Two values are equal when a key
// entered for one may be used for the other.
type Destination struct {
	// Provider is the provider name.
	Provider string
	// Address is the effective base URL without user name and password: the
	// scheme and host in lower case except for an IPv6 zone, the port filled
	// in, and the path, query and fragment as written. Trailing slashes are
	// removed when there is neither a query nor a fragment. A URL without
	// scheme or host is kept as it is.
	Address string
}

// NewDestination returns the destination of a model or deployment with the
// given provider, stored base URL and AWS region.
//
// The address is taken from the base URL for every provider. The Azure
// deployment name and API version and the Google Cloud project and location are
// not part of it: they select something below that address. The exception is
// Bedrock with an empty base URL, where the region selects the endpoint.
func NewDestination(providerName, baseURL, region string) Destination {
	return Destination{
		Provider: providerName,
		Address:  address(EffectiveBaseURL(providerName, baseURL, region)),
	}
}

// address normalizes rawURL for comparison: scheme and host in lower case, the
// port written without leading zeros with the default port of http and https
// filled in, and user name and password dropped. What follows the host is taken
// from the raw text, so nothing in it is decoded or cleaned; only trailing
// slashes are removed, and only without a query or fragment.
func address(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return rawURL
	}
	port := u.Port()
	if trimmed := strings.TrimLeft(port, "0"); trimmed != "" {
		port = trimmed
	} else if port != "" {
		port = "0"
	}
	if port == "" {
		switch u.Scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	_, rest, _ := strings.Cut(rawURL, "://")
	path := ""
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		path = rest[i:]
	}
	if !strings.ContainsAny(path, "?#") {
		path = strings.TrimRight(path, "/")
	}
	return u.Scheme + "://" + net.JoinHostPort(lowerHost(u.Hostname()), port) + path
}

// lowerHost lower cases a host name or address. The zone of an IPv6 address
// names a network interface and is case sensitive, so it is left alone.
func lowerHost(host string) string {
	if strings.Contains(host, ":") {
		if addr, zone, ok := strings.Cut(host, "%"); ok {
			return lowerASCII(addr) + "%" + zone
		}
	}
	return lowerASCII(host)
}

// lowerASCII lower cases the ASCII letters of s. Other characters are left
// alone: Unicode case mapping can turn one host name into a different one.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}
