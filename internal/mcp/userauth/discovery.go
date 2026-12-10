package userauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ErrDiscoveryFailed is returned (wrapped) when the OAuth configuration of an
// MCP server cannot be discovered. The wrapped message never contains content
// received from the server.
var ErrDiscoveryFailed = errors.New("oauth discovery failed")

// Discovery is the OAuth configuration found for an MCP server.
type Discovery struct {
	// Resource is the RFC 8707 resource indicator the server's protected
	// resource metadata names.
	Resource string
	// Issuer is the authorization server issuer identifier.
	Issuer string
	// AuthorizationEndpoint, TokenEndpoint, RevocationEndpoint and
	// RegistrationEndpoint are the endpoints the authorization server
	// advertises; RevocationEndpoint and RegistrationEndpoint may be empty.
	AuthorizationEndpoint string
	TokenEndpoint         string
	RevocationEndpoint    string
	RegistrationEndpoint  string
	// Scopes is the space separated scope string to request: the scopes the
	// server asks for, or the scopes its metadata lists, plus offline_access
	// when the authorization server offers it.
	Scopes string
	// CIMDSupported reports that the authorization server accepts client ID
	// metadata documents as client identifiers.
	CIMDSupported bool
	// IssParameterSupported reports that the authorization server returns the
	// iss parameter on authorization responses (RFC 9207).
	IssParameterSupported bool
}

// protectedResourceMetadata is the subset of RFC 9728 metadata used.
type protectedResourceMetadata struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

// authorizationServerMetadata is the subset of RFC 8414 metadata used.
type authorizationServerMetadata struct {
	Issuer                        string   `json:"issuer"`
	AuthorizationEndpoint         string   `json:"authorization_endpoint"`
	TokenEndpoint                 string   `json:"token_endpoint"`
	RevocationEndpoint            string   `json:"revocation_endpoint"`
	RegistrationEndpoint          string   `json:"registration_endpoint"`
	ScopesSupported               []string `json:"scopes_supported"`
	ResponseTypesSupported        []string `json:"response_types_supported"`
	GrantTypesSupported           []string `json:"grant_types_supported"`
	CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported"`
	IssParameterSupported         bool     `json:"authorization_response_iss_parameter_supported"`
	CIMDSupported                 bool     `json:"client_id_metadata_document_supported"`
}

func discoveryErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrDiscoveryFailed, fmt.Sprintf(format, args...))
}

// parseHTTPSURL parses raw and requires an absolute https URL without
// credentials or fragment.
func parseHTTPSURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("not an absolute url")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, errors.New("url must use https")
	}
	if u.User != nil {
		return nil, errors.New("url must not contain credentials")
	}
	if u.Fragment != "" {
		return nil, errors.New("url must not contain a fragment")
	}
	return u, nil
}

// originOf returns scheme, lower-cased host and effective port of u.
func originOf(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return "https://" + strings.ToLower(u.Hostname()) + ":" + port
}

// sameResource reports whether the resource identifier of the protected
// resource metadata is the URL of the server, as RFC 9728 section 3.3 requires:
// same scheme, host, port, path and query. Scheme and host compare without
// case.
func sameResource(resource, server *url.URL) bool {
	return originOf(resource) == originOf(server) &&
		resource.EscapedPath() == server.EscapedPath() &&
		resource.RawQuery == server.RawQuery
}

// fetchJSON GETs rawURL and returns the body of a 200 response. A non-200
// status yields statusError; the body is never included in errors.
func (s *Service) fetchJSON(ctx context.Context, rawURL string) ([]byte, error) {
	if _, err := parseHTTPSURL(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("build request")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, errors.New("request failed")
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response body
	body, err := readCapped(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &statusError{status: resp.StatusCode}
	}
	return body, nil
}

// statusError reports an unexpected HTTP status without any body content.
type statusError struct{ status int }

// Error implements error.
func (e *statusError) Error() string { return fmt.Sprintf("endpoint returned HTTP %d", e.status) }

// readCapped reads at most maxResponseBytes from r and fails when more is
// available.
func readCapped(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxResponseBytes+1))
	if err != nil {
		return nil, errors.New("read response")
	}
	if int64(len(body)) > maxResponseBytes {
		return nil, errors.New("response too large")
	}
	return body, nil
}

// decodeJSON decodes body into v without echoing decoder errors, which can
// quote the input.
func decodeJSON(body []byte, v any) error {
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(v); err != nil {
		return errors.New("response is not valid json")
	}
	return nil
}

// resourceMetadataFromChallenge extracts the resource_metadata and scope
// parameters of a Bearer challenge in a WWW-Authenticate header value.
func resourceMetadataFromChallenge(values []string) (metadataURL, scope string) {
	for _, v := range values {
		trimmed := strings.TrimSpace(v)
		if len(trimmed) < 6 || !strings.EqualFold(trimmed[:6], "bearer") {
			continue
		}
		params := parseAuthParams(trimmed[6:])
		if metadataURL == "" {
			metadataURL = params["resource_metadata"]
		}
		if scope == "" {
			scope = params["scope"]
		}
	}
	return metadataURL, scope
}

// parseAuthParams parses the comma separated auth-param list of a challenge.
func parseAuthParams(s string) map[string]string {
	out := make(map[string]string)
	s = strings.TrimSpace(s)
	for len(s) > 0 {
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			break
		}
		name := strings.ToLower(strings.Trim(strings.TrimSpace(s[:eq]), ","))
		s = strings.TrimSpace(s[eq+1:])
		var value string
		if strings.HasPrefix(s, `"`) {
			end := 1
			var sb strings.Builder
			for end < len(s) && s[end] != '"' {
				if s[end] == '\\' && end+1 < len(s) {
					end++
				}
				sb.WriteByte(s[end])
				end++
			}
			value = sb.String()
			if end < len(s) {
				end++
			}
			s = s[end:]
		} else {
			end := strings.IndexByte(s, ',')
			if end < 0 {
				end = len(s)
			}
			value = strings.TrimSpace(s[:end])
			s = s[end:]
		}
		s = strings.TrimLeft(strings.TrimSpace(s), ",")
		s = strings.TrimSpace(s)
		if name != "" {
			out[name] = value
		}
	}
	return out
}

// probeChallenge sends an unauthenticated initialize request to serverURL and
// returns the resource_metadata and scope of a Bearer challenge when the
// server answers 401.
func (s *Service) probeChallenge(ctx context.Context, serverURL string) (metadataURL, scope string) {
	const body = `{"jsonrpc":"2.0","id":"probe","method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"voidllm","version":"probe"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, strings.NewReader(body))
	if err != nil {
		return "", ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close() //nolint:errcheck // the probe body is not read
	if resp.StatusCode != http.StatusUnauthorized {
		return "", ""
	}
	return resourceMetadataFromChallenge(resp.Header.Values("WWW-Authenticate"))
}

// protectedResourceCandidates lists the well-known URLs of the protected
// resource metadata of server, path-inserted first and the root as fallback.
func protectedResourceCandidates(server *url.URL) []string {
	origin := "https://" + server.Host
	const wk = "/.well-known/oauth-protected-resource"
	path := strings.TrimSuffix(server.EscapedPath(), "/")
	if path == "" {
		return []string{origin + wk}
	}
	return []string{origin + wk + path, origin + wk}
}

// authorizationServerCandidates lists the metadata URLs tried for issuer:
// RFC 8414 with path insertion, then the OpenID Connect configurations.
func authorizationServerCandidates(issuer *url.URL) []string {
	origin := "https://" + issuer.Host
	path := strings.TrimSuffix(issuer.EscapedPath(), "/")
	if path == "" {
		return []string{
			origin + "/.well-known/oauth-authorization-server",
			origin + "/.well-known/openid-configuration",
		}
	}
	return []string{
		origin + "/.well-known/oauth-authorization-server" + path,
		origin + "/.well-known/openid-configuration" + path,
		origin + path + "/.well-known/openid-configuration",
	}
}

// Discover finds the OAuth configuration of the MCP server at serverURL. The
// protected resource metadata is taken from the server's WWW-Authenticate
// challenge or its well-known locations; the authorization server is the first
// one the metadata lists whose own metadata is valid, or the server's own
// origin when no resource metadata exists. Only https is used, redirects are
// never followed and every response is size capped.
func (s *Service) Discover(ctx context.Context, serverURL string) (*Discovery, error) {
	server, err := parseHTTPSURL(serverURL)
	if err != nil {
		return nil, discoveryErr("server url: %v", err)
	}

	challengeURL, challengeScope := s.probeChallenge(ctx, serverURL)

	var prm *protectedResourceMetadata
	candidates := protectedResourceCandidates(server)
	if challengeURL != "" {
		candidates = append([]string{challengeURL}, candidates...)
	}
	for _, candidate := range candidates {
		body, fetchErr := s.fetchJSON(ctx, candidate)
		if fetchErr != nil {
			continue
		}
		var meta protectedResourceMetadata
		if decodeJSON(body, &meta) != nil || meta.Resource == "" {
			continue
		}
		prm = &meta
		break
	}

	var issuers []string
	resource := serverURL
	var resourceScopes []string
	if prm != nil {
		resourceURL, resErr := parseHTTPSURL(prm.Resource)
		if resErr != nil || !sameResource(resourceURL, server) {
			return nil, discoveryErr("protected resource metadata does not describe this server")
		}
		resource = prm.Resource
		resourceScopes = prm.ScopesSupported
		issuers = prm.AuthorizationServers
		if len(issuers) == 0 {
			return nil, discoveryErr("protected resource metadata lists no authorization server")
		}
	} else {
		issuers = []string{"https://" + server.Host}
	}

	var as *authorizationServerMetadata
	var lastErr error
	for _, issuer := range issuers {
		meta, asErr := s.fetchAuthorizationServer(ctx, issuer)
		if asErr != nil {
			lastErr = asErr
			continue
		}
		as = meta
		break
	}
	if as == nil {
		if lastErr == nil {
			lastErr = errors.New("no authorization server")
		}
		return nil, discoveryErr("authorization server metadata: %v", lastErr)
	}

	scopes := challengeScope
	if scopes == "" {
		scopes = strings.Join(resourceScopes, " ")
	}
	if containsString(as.ScopesSupported, "offline_access") && !containsString(strings.Fields(scopes), "offline_access") &&
		(len(as.GrantTypesSupported) == 0 || containsString(as.GrantTypesSupported, "refresh_token")) {
		scopes = strings.TrimSpace(scopes + " offline_access")
	}

	return &Discovery{
		Resource:              resource,
		Issuer:                as.Issuer,
		AuthorizationEndpoint: as.AuthorizationEndpoint,
		TokenEndpoint:         as.TokenEndpoint,
		RevocationEndpoint:    as.RevocationEndpoint,
		RegistrationEndpoint:  as.RegistrationEndpoint,
		Scopes:                scopes,
		CIMDSupported:         as.CIMDSupported,
		IssParameterSupported: as.IssParameterSupported,
	}, nil
}

// fetchAuthorizationServer loads and validates the metadata of issuer.
func (s *Service) fetchAuthorizationServer(ctx context.Context, issuer string) (*authorizationServerMetadata, error) {
	issuerURL, err := parseHTTPSURL(issuer)
	if err != nil {
		return nil, errors.New("issuer is not a valid https url")
	}
	for _, candidate := range authorizationServerCandidates(issuerURL) {
		body, fetchErr := s.fetchJSON(ctx, candidate)
		if fetchErr != nil {
			continue
		}
		var meta authorizationServerMetadata
		if decodeJSON(body, &meta) != nil || meta.Issuer != issuer {
			continue
		}
		if validateErr := validateAuthorizationServer(&meta); validateErr != nil {
			return nil, validateErr
		}
		return &meta, nil
	}
	return nil, errors.New("no valid metadata document found")
}

// validateAuthorizationServer checks the properties the flow depends on.
func validateAuthorizationServer(m *authorizationServerMetadata) error {
	for name, raw := range map[string]string{
		"authorization_endpoint": m.AuthorizationEndpoint,
		"token_endpoint":         m.TokenEndpoint,
	} {
		if _, err := parseHTTPSURL(raw); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for name, raw := range map[string]string{
		"revocation_endpoint":   m.RevocationEndpoint,
		"registration_endpoint": m.RegistrationEndpoint,
	} {
		if raw == "" {
			continue
		}
		if _, err := parseHTTPSURL(raw); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if !containsString(m.CodeChallengeMethodsSupported, "S256") {
		return errors.New("authorization server does not support PKCE S256")
	}
	if len(m.ResponseTypesSupported) > 0 && !containsString(m.ResponseTypesSupported, "code") {
		return errors.New("authorization server does not support the code response type")
	}
	if len(m.GrantTypesSupported) > 0 && !containsString(m.GrantTypesSupported, "authorization_code") {
		return errors.New("authorization server does not support the authorization_code grant")
	}
	return nil
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
