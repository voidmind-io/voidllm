package provider

import (
	"net"
	"net/url"
	"strings"
)

// Destination identifies the server a model or deployment talks to, and so the
// server a stored upstream API key is sent to. Two values are equal when a key
// entered for one may be used for the other.
type Destination struct {
	// Provider is the provider name.
	Provider string
	// Origin is the scheme, host and port of the effective base URL, the host
	// in lower case except for an IPv6 zone. A URL without scheme or host is
	// kept as it is.
	Origin string
}

// NewDestination returns the destination of a model or deployment with the
// given provider, stored base URL and AWS region.
//
// The host is taken from the base URL for every provider: the Azure deployment
// name and API version and the Google Cloud project and location only become
// part of the path and query. The exception is Bedrock with an empty base URL,
// where the region selects the endpoint.
func NewDestination(providerName, baseURL, region string) Destination {
	return Destination{
		Provider: providerName,
		Origin:   origin(EffectiveBaseURL(providerName, baseURL, region)),
	}
}

// origin reduces rawURL to scheme, host and port, with the port written
// without leading zeros and the default port of http and https filled in.
func origin(rawURL string) string {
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
	return u.Scheme + "://" + net.JoinHostPort(lowerHost(u.Hostname()), port)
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
