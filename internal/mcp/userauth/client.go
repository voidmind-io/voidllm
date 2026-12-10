package userauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// Client identification modes stored in mcp_servers.oauth_client_mode.
const (
	// ClientModeManual uses a client id (and optional secret) an administrator
	// entered.
	ClientModeManual = "manual"
	// ClientModeCIMD uses VoidLLM's client ID metadata document URL as client id.
	ClientModeCIMD = "cimd"
	// ClientModeDCR uses a client obtained through dynamic client registration.
	ClientModeDCR = "dcr"
)

// ErrNoClientIdentity is returned when no way to identify VoidLLM to an
// authorization server is available.
var ErrNoClientIdentity = errors.New("no way to identify voidllm to the authorization server")

// ChooseClientMode picks how VoidLLM identifies itself to the authorization
// server described by d: an administrator supplied client id wins, then a
// client ID metadata document when the server supports it and a public URL is
// configured, then dynamic registration. It returns ErrNoClientIdentity when
// none applies.
func (s *Service) ChooseClientMode(d *Discovery, manualClientID string) (string, error) {
	switch {
	case manualClientID != "":
		return ClientModeManual, nil
	case d.CIMDSupported && d.IssParameterSupported && s.publicURL != "":
		return ClientModeCIMD, nil
	case d.RegistrationEndpoint != "":
		return ClientModeDCR, nil
	}
	if d.CIMDSupported && !d.IssParameterSupported {
		return "", fmt.Errorf("%w: the server supports client id metadata documents but does not return the iss parameter they require, and offers no dynamic registration; enter a client id and secret", ErrNoClientIdentity)
	}
	return "", fmt.Errorf("%w: the server supports neither client id metadata documents nor dynamic registration; enter a client id and secret", ErrNoClientIdentity)
}

// clientMetadata is the OAuth client metadata document (draft-ietf-oauth-client-id-metadata-document).
type clientMetadata struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

// ClientMetadataDocument returns VoidLLM's client ID metadata document, served
// at ClientMetadataURL. It is nil when sign-in is not enabled.
func (s *Service) ClientMetadataDocument() ([]byte, error) {
	if !s.Enabled() {
		return nil, errors.New("public url is not configured")
	}
	return json.Marshal(clientMetadata{
		ClientID:                s.ClientMetadataURL(),
		ClientName:              "VoidLLM",
		RedirectURIs:            []string{s.RedirectURI()},
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
	})
}

// RegisteredClient is a client obtained through dynamic registration.
type RegisteredClient struct {
	// ClientID is the issued client identifier.
	ClientID string
	// ClientSecret is the issued secret, empty for a public client.
	ClientSecret string
	// Created is true when this call registered a new client, false when an
	// existing registration for the same redirect URI was reused.
	Created bool
	// row is the stored registration this call made and previous the one it
	// replaced, for RollBack.
	row      db.MCPOAuthClient
	previous *db.MCPOAuthClient
}

// RollBack undoes the registration this call made, for a caller whose server
// update did not install it. It removes exactly that registration, and only
// while no server has its client installed, and restores the one it replaced.
// It does nothing for a reused registration.
func (r *RegisteredClient) RollBack(ctx context.Context, s *Service) error {
	if !r.Created {
		return nil
	}
	return s.db.RollBackMCPOAuthClient(ctx, r.row, r.previous)
}

// RecordManualClient records that the administrator supplied client clientID
// of the authorization server d describes is to be used with the redirect URI a
// sign-in will send (see RedirectURIFor). Begin refuses to send a redirect URI
// no registration record names, so a change of that URI (a new public URL, an
// authorization server that starts or stops returning iss) is noticed.
func (s *Service) RecordManualClient(ctx context.Context, serverID string, d *Discovery, clientID string) error {
	return s.db.UpsertMCPOAuthClient(ctx, db.MCPOAuthClient{
		ServerID: serverID, Issuer: d.Issuer, ClientID: clientID,
		RedirectURI: s.RedirectURIFor(d.Issuer, d.IssParameterSupported),
	})
}

// registrationRequest is the RFC 7591 client registration request.
type registrationRequest struct {
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	Scope                   string   `json:"scope,omitempty"`
}

// registrationResponse is the subset of the RFC 7591 response that is used.
type registrationResponse struct {
	ClientID                string `json:"client_id"`
	ClientSecret            string `json:"client_secret"`
	RegistrationAccessToken string `json:"registration_access_token"`
}

// RegisterClient registers VoidLLM with the authorization server of d through
// dynamic client registration (RFC 7591) for serverID and stores the issued
// client, with its secrets encrypted and the redirect URI it was registered
// with, in mcp_oauth_clients. An existing registration is reused only when it
// was made with the very redirect URI a sign-in sends now (it depends on the
// public URL and on whether the authorization server returns iss); otherwise a
// new one is made.
func (s *Service) RegisterClient(ctx context.Context, serverID string, d *Discovery) (*RegisteredClient, error) {
	if !s.Enabled() {
		return nil, errors.New("public url is not configured")
	}
	if d.RegistrationEndpoint == "" {
		return nil, fmt.Errorf("%w: no registration endpoint", ErrNoClientIdentity)
	}

	redirectURI := s.RedirectURIFor(d.Issuer, d.IssParameterSupported)
	existing, existingErr := s.db.GetMCPOAuthClient(ctx, serverID, d.Issuer)
	if existingErr == nil && existing.RedirectURI == redirectURI {
		out := &RegisteredClient{ClientID: existing.ClientID}
		if existing.ClientSecretEnc != nil && *existing.ClientSecretEnc != "" {
			secret, decErr := crypto.DecryptString(*existing.ClientSecretEnc, s.encKey, clientAAD(serverID, d.Issuer))
			if decErr != nil {
				return nil, errors.New("decrypt registered client secret")
			}
			out.ClientSecret = secret
		}
		return out, nil
	} else if existingErr != nil && !errors.Is(existingErr, db.ErrNotFound) {
		return nil, fmt.Errorf("load registered client: %w", existingErr)
	}

	payload, err := json.Marshal(registrationRequest{
		ClientName:              "VoidLLM",
		RedirectURIs:            []string{redirectURI},
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
		Scope:                   d.Scopes,
	})
	if err != nil {
		return nil, errors.New("build registration request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.RegistrationEndpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("build registration request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, errors.New("registration request failed")
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response body
	body, err := readCapped(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return nil, &statusError{status: resp.StatusCode}
	}
	var reg registrationResponse
	if err := decodeJSON(body, &reg); err != nil {
		return nil, err
	}
	if reg.ClientID == "" {
		return nil, errors.New("registration response has no client id")
	}

	record := db.MCPOAuthClient{ServerID: serverID, Issuer: d.Issuer, ClientID: reg.ClientID, RedirectURI: redirectURI}
	if reg.ClientSecret != "" {
		enc, encErr := crypto.EncryptString(reg.ClientSecret, s.encKey, clientAAD(serverID, d.Issuer))
		if encErr != nil {
			return nil, errors.New("encrypt client secret")
		}
		record.ClientSecretEnc = &enc
	}
	if reg.RegistrationAccessToken != "" {
		enc, encErr := crypto.EncryptString(reg.RegistrationAccessToken, s.encKey, clientAAD(serverID, d.Issuer))
		if encErr != nil {
			return nil, errors.New("encrypt registration access token")
		}
		record.RegistrationAccessTokenEnc = &enc
	}
	if err := s.db.UpsertMCPOAuthClient(ctx, record); err != nil {
		return nil, fmt.Errorf("store registered client: %w", err)
	}
	stored, err := s.db.GetMCPOAuthClient(ctx, serverID, d.Issuer)
	if err != nil {
		return nil, fmt.Errorf("reload registered client: %w", err)
	}
	out := &RegisteredClient{ClientID: reg.ClientID, ClientSecret: reg.ClientSecret, Created: true, row: *stored}
	if existingErr == nil {
		out.previous = existing
	}
	return out, nil
}
