// Package userauth implements per-user OAuth 2.1 sign-in for MCP servers whose
// auth type is oauth_user: discovery of the protected resource and its
// authorization server (RFC 9728, RFC 8414), client identification (manual,
// client ID metadata document or dynamic registration), the authorization code
// flow with PKCE and resource indicators (RFC 7636, RFC 8707), and storage,
// refresh and revocation of the resulting per-user tokens.
//
// Token material is never logged and never part of an error message.
package userauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/mcp"
)

// Timing and size constants of the flow.
const (
	// StateTTL is how long a started authorization stays valid.
	StateTTL = 10 * time.Minute
	// refreshSkew is how long before expiry an access token counts as expired.
	refreshSkew = 30 * time.Second
	// memoryTTL bounds how long a decrypted access token is kept in memory
	// before the stored row is consulted again.
	memoryTTL = time.Minute
	// maxResponseBytes caps every response read from a discovery, registration,
	// token or revocation endpoint.
	maxResponseBytes int64 = 1 << 20
	// requestTimeout bounds one request to an authorization server.
	requestTimeout = 20 * time.Second
	// stateRetention is how long used and expired states are kept before the
	// periodic cleanup removes them.
	stateRetention = time.Hour
	// maxMemoryTokens bounds the in-memory token cache.
	maxMemoryTokens = 4096
	// maxEpochs bounds the table of per-(server, user) epochs.
	maxEpochs = 16384
)

// Event kinds reported through Config.OnEvent.
const (
	// EventConnect is a user connecting an account.
	EventConnect = "connect"
	// EventDisconnect is a user disconnecting an account.
	EventDisconnect = "disconnect"
	// EventRefreshFailed is a token refresh the authorization server refused.
	EventRefreshFailed = "refresh_failed"
)

// Event describes a sign-in lifecycle change for the audit log. It carries
// identifiers only, never token material.
type Event struct {
	// Kind is one of the Event constants.
	Kind     string
	ServerID string
	UserID   string
	OrgID    string
}

// ServerLookup resolves an MCP server by ID, typically from an in-memory cache.
type ServerLookup interface {
	// GetByID returns the active server with the given ID.
	GetByID(serverID string) (*db.MCPServer, bool)
}

// Config holds the dependencies of a Service.
type Config struct {
	// DB persists tokens, states and registered clients.
	DB *db.DB
	// EncryptionKey is the AES-256-GCM key tokens are encrypted with.
	EncryptionKey []byte
	// HTTPClient talks to authorization servers. It must refuse internal
	// addresses unless private URLs are allowed; redirects are disabled by the
	// Service on its own copy.
	HTTPClient *http.Client
	// PublicURL is server.public_url: the externally reachable https origin of
	// VoidLLM. Empty disables sign-in.
	PublicURL string
	// ClientMetadataURL is server.oauth_client_metadata_url: where the client
	// metadata document is hosted when that is not VoidLLM itself. Empty means
	// PublicURL + "/oauth/client-metadata.json".
	ClientMetadataURL string
	// Resolver resolves the host of the client metadata URL for the public
	// reachability check. Nil means net.DefaultResolver.
	Resolver HostResolver
	// Servers resolves servers without a database read; nil falls back to DB.
	Servers ServerLookup
	// Log receives operational messages. It never receives token material.
	Log *slog.Logger
	// RefreshLeaseTTL is how long one instance holds the right to call the
	// token endpoint for a (server, user). Zero means 30 seconds.
	RefreshLeaseTTL time.Duration
	// OnEvent, when non-nil, receives lifecycle events for auditing. It must
	// not block.
	OnEvent func(Event)
}

// Service performs the per-user OAuth flow and supplies per-user tokens to the
// MCP transport. It implements mcp.UserTokenSource. All methods are safe for
// concurrent use.
type Service struct {
	db        *db.DB
	encKey    []byte
	client    *http.Client
	publicURL string
	// metadataURL is the configured override of the client metadata URL.
	metadataURL string
	resolver    HostResolver
	servers     ServerLookup
	log         *slog.Logger
	onEvent     func(Event)
	now         func() time.Time

	refreshFlight singleflight.Group

	metaFlight singleflight.Group
	metaMu     sync.Mutex
	metaPublic bool
	metaUntil  time.Time

	// leaseTTL is how long a refresh lease is held.
	leaseTTL time.Duration

	memMu  sync.Mutex
	memory map[string]memoryToken
	// epochs counts invalidations per (server, user); epochBase advances when the
	// table is reset, so a reset never makes an old epoch current again.
	epochs    map[string]uint64
	epochBase uint64
}

// memoryToken is a decrypted access token held briefly in memory so the hot
// path does not read and decrypt the stored row on every request.
type memoryToken struct {
	access  string
	expires time.Time
	loaded  time.Time
	binding db.OAuthUserBinding
}

var _ mcp.UserTokenSource = (*Service)(nil)

// NewService creates a Service from cfg.
func NewService(cfg Config) *Service {
	client := http.Client{Timeout: requestTimeout}
	if cfg.HTTPClient != nil {
		client = *cfg.HTTPClient
		if client.Timeout == 0 {
			client.Timeout = requestTimeout
		}
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	leaseTTL := cfg.RefreshLeaseTTL
	if leaseTTL <= 0 {
		leaseTTL = refreshLeaseTTL
	}
	resolver := cfg.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	return &Service{
		db:          cfg.DB,
		encKey:      cfg.EncryptionKey,
		client:      &client,
		publicURL:   cfg.PublicURL,
		metadataURL: cfg.ClientMetadataURL,
		resolver:    resolver,
		servers:     cfg.Servers,
		log:         log,
		onEvent:     cfg.OnEvent,
		now:         time.Now,
		memory:      make(map[string]memoryToken),
		epochs:      make(map[string]uint64),
		leaseTTL:    leaseTTL,
	}
}

// Enabled reports whether sign-in is available, which requires a public URL.
func (s *Service) Enabled() bool { return s.publicURL != "" }

// PublicURL returns the configured public origin.
func (s *Service) PublicURL() string { return s.publicURL }

// RedirectURI returns the plain OAuth redirect URI, the only one the client
// metadata document lists.
func (s *Service) RedirectURI() string {
	return s.publicURL + "/api/v1/mcp/oauth/callback"
}

// IssuerKey returns the short stable key of an issuer used in its dedicated
// callback path: the first 16 hex digits of the SHA-256 of the issuer string.
func IssuerKey(issuer string) string {
	return hashState(issuer)[:16]
}

// RedirectURIFor returns the redirect URI used with the authorization server
// issuer. A server that returns the iss parameter (RFC 9207) shares the plain
// callback; for one that does not, the redirect URI is specific to its issuer,
// so a response arriving on it cannot come from another authorization server.
func (s *Service) RedirectURIFor(issuer string, issSupported bool) string {
	if issSupported {
		return s.RedirectURI()
	}
	return s.RedirectURI() + "/" + IssuerKey(issuer)
}

// ClientMetadataURL returns the URL of VoidLLM's client ID metadata document,
// which is also the client_id used with servers that support such documents.
func (s *Service) ClientMetadataURL() string {
	if s.metadataURL != "" {
		return s.metadataURL
	}
	return s.publicURL + "/oauth/client-metadata.json"
}

func (s *Service) emit(ev Event) {
	if s.onEvent != nil {
		s.onEvent(ev)
	}
}

// hashState returns the SHA-256 hex digest under which a state is stored.
func hashState(state string) string {
	sum := sha256.Sum256([]byte(state))
	return hex.EncodeToString(sum[:])
}

// tokenAAD binds an encrypted token to its server and user.
func tokenAAD(serverID, userID string) []byte {
	return []byte("mcp_user_token:" + serverID + ":" + userID)
}

// serverAAD binds a server credential to its row, as the admin API does.
func serverAAD(serverID string) []byte {
	return []byte("mcp_server:" + serverID)
}

// stateAAD binds an encrypted state secret to its hashed state.
func stateAAD(stateHash string) []byte {
	return []byte("mcp_oauth_state:" + stateHash)
}

// clientAAD binds a registered client's secrets to server and issuer.
func clientAAD(serverID, issuer string) []byte {
	return []byte("mcp_oauth_client:" + serverID + ":" + issuer)
}

// lookupServer returns the server with the given ID from the cache, falling
// back to the database.
func (s *Service) lookupServer(ctx context.Context, serverID string) (*db.MCPServer, error) {
	if s.servers != nil {
		if srv, ok := s.servers.GetByID(serverID); ok {
			return srv, nil
		}
	}
	srv, err := s.db.GetMCPServer(ctx, serverID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, fmt.Errorf("mcp server: %w", db.ErrNotFound)
		}
		return nil, fmt.Errorf("load mcp server: %w", err)
	}
	return srv, nil
}

// RunCleanup runs Cleanup every interval (10 minutes when not positive) until
// ctx is done.
func (s *Service) RunCleanup(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 10 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Cleanup(ctx)
		}
	}
}

// Cleanup removes authorization states that expired or were used more than an
// hour ago and token sets of deleted servers and users.
func (s *Service) Cleanup(ctx context.Context) {
	if _, err := s.db.PurgeMCPOAuthStates(ctx, s.now().Add(-stateRetention)); err != nil {
		s.log.LogAttrs(ctx, slog.LevelWarn, "mcp oauth: purge states", slog.String("error", err.Error()))
	}
	if _, err := s.db.PurgeOrphanMCPUserTokens(ctx); err != nil {
		s.log.LogAttrs(ctx, slog.LevelWarn, "mcp oauth: purge orphan tokens", slog.String("error", err.Error()))
	}
}
