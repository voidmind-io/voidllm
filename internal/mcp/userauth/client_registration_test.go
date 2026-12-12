package userauth_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/mcp/userauth"
)

// countingResolver resolves every host to addrs (or fails with err) and counts
// the lookups.
type countingResolver struct {
	addrs []string
	err   error
	calls atomic.Int32
	mu    sync.Mutex
	hosts []string
}

func (r *countingResolver) LookupHost(_ context.Context, host string) ([]string, error) {
	r.calls.Add(1)
	r.mu.Lock()
	r.hosts = append(r.hosts, host)
	r.mu.Unlock()
	return r.addrs, r.err
}

func TestClientMetadataPublic(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		addrs []string
		err   error
		want  bool
	}{
		{"public", []string{"93.184.216.34"}, nil, true},
		{"public ipv6", []string{"2606:2800:220:1::1"}, nil, true},
		{"public ipv4-mapped", []string{"::ffff:93.184.216.34"}, nil, true},
		{"private rfc1918", []string{"192.168.178.10"}, nil, false},
		{"private ula", []string{"fd12:3456::1"}, nil, false},
		{"loopback", []string{"127.0.0.1"}, nil, false},
		{"loopback ipv6", []string{"::1"}, nil, false},
		{"link local", []string{"169.254.1.1"}, nil, false},
		{"link local ipv6", []string{"fe80::1"}, nil, false},
		{"cgnat", []string{"100.64.0.5"}, nil, false},
		{"documentation 192.0.2", []string{"192.0.2.10"}, nil, false},
		{"documentation 198.51.100", []string{"198.51.100.10"}, nil, false},
		{"documentation 203.0.113", []string{"203.0.113.10"}, nil, false},
		{"documentation ipv6", []string{"2001:db8::1"}, nil, false},
		{"documentation ipv6 3fff", []string{"3fff::1"}, nil, false},
		{"benchmarking ipv6", []string{"2001:2::1"}, nil, false},
		{"benchmarking", []string{"198.18.0.1"}, nil, false},
		{"benchmarking upper half", []string{"198.19.255.1"}, nil, false},
		{"multicast", []string{"224.0.0.1"}, nil, false},
		{"multicast ipv6", []string{"ff02::1"}, nil, false},
		{"unspecified", []string{"0.0.0.0"}, nil, false},
		{"unspecified ipv6", []string{"::"}, nil, false},
		{"reserved", []string{"240.0.0.1"}, nil, false},
		{"broadcast", []string{"255.255.255.255"}, nil, false},
		{"mapped private", []string{"::ffff:10.0.0.1"}, nil, false},
		{"mapped loopback", []string{"::ffff:127.0.0.1"}, nil, false},
		{"mapped documentation", []string{"::ffff:192.0.2.1"}, nil, false},
		{"mapped cgnat", []string{"::ffff:100.64.0.1"}, nil, false},
		{"one private among public", []string{"93.184.216.34", "10.0.0.1"}, nil, false},
		{"unparseable answer", []string{"not-an-ip"}, nil, false},
		{"unresolvable", nil, errors.New("no such host"), false},
		{"empty answer", nil, nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &countingResolver{addrs: tc.addrs, err: tc.err}
			svc := userauth.NewService(userauth.Config{PublicURL: "https://llm.example.com", Resolver: r})
			if got := svc.ClientMetadataPublic(context.Background()); got != tc.want {
				t.Errorf("ClientMetadataPublic = %v, want %v", got, tc.want)
			}
			svc.ClientMetadataPublic(context.Background())
			if n := r.calls.Load(); n != 1 {
				t.Errorf("lookups = %d, want 1 (result is cached)", n)
			}
		})
	}
}

func TestClientMetadataPublic_IPLiteralAndDisabled(t *testing.T) {
	t.Parallel()
	r := &countingResolver{err: errors.New("must not be called")}
	if svc := userauth.NewService(userauth.Config{PublicURL: "https://10.1.2.3", Resolver: r}); svc.ClientMetadataPublic(context.Background()) {
		t.Error("private ip literal is public")
	}
	if svc := userauth.NewService(userauth.Config{PublicURL: "https://93.184.216.34", Resolver: r}); !svc.ClientMetadataPublic(context.Background()) {
		t.Error("public ip literal is not public")
	}
	if n := r.calls.Load(); n != 0 {
		t.Errorf("lookups for ip literals = %d, want 0", n)
	}
	if svc := userauth.NewService(userauth.Config{Resolver: r}); svc.ClientMetadataPublic(context.Background()) {
		t.Error("service without public url reports a public document")
	}
}

func TestClientMetadataPublic_UsesOverrideURL(t *testing.T) {
	t.Parallel()
	r := &countingResolver{addrs: []string{"93.184.216.34"}}
	svc := userauth.NewService(userauth.Config{
		PublicURL:         "https://llm.internal.example",
		ClientMetadataURL: "https://docs.example.org/clients/voidllm.json",
		Resolver:          r,
	})
	if !svc.ClientMetadataPublic(context.Background()) {
		t.Error("override host resolving to a public address should be public")
	}
	if len(r.hosts) != 1 || r.hosts[0] != "docs.example.org" {
		t.Errorf("looked up %v, want only docs.example.org", r.hosts)
	}
	if got := svc.ClientMetadataURL(); got != "https://docs.example.org/clients/voidllm.json" {
		t.Errorf("ClientMetadataURL = %q", got)
	}
	doc, err := svc.ClientMetadataDocument()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), `"client_id":"https://docs.example.org/clients/voidllm.json"`) {
		t.Errorf("document client_id is not the override URL: %s", doc)
	}
}

func TestChooseClientMode_Matrix(t *testing.T) {
	t.Parallel()
	public := &countingResolver{addrs: []string{"93.184.216.34"}}
	private := &countingResolver{addrs: []string{"192.168.178.10"}}

	cimdOnly := userauth.Discovery{CIMDSupported: true, IssParameterSupported: true}
	dcrOnly := userauth.Discovery{RegistrationEndpoint: "https://as.example/register"}
	both := userauth.Discovery{CIMDSupported: true, IssParameterSupported: true, RegistrationEndpoint: "https://as.example/register"}
	neither := userauth.Discovery{}

	tests := []struct {
		name     string
		disc     userauth.Discovery
		resolver *countingResolver
		manual   string
		pref     string
		want     string
		wantErr  string
		reason   string
	}{
		{name: "manual wins over dcr preference", disc: both, resolver: public, manual: "id", pref: "dcr", want: userauth.ClientModeManual},
		{name: "manual wins with nothing offered", disc: neither, resolver: private, manual: "id", pref: "cimd", want: userauth.ClientModeManual},

		{name: "cimd with cimd", disc: cimdOnly, resolver: public, pref: "cimd", want: userauth.ClientModeCIMD},
		{name: "cimd forced with private document", disc: both, resolver: private, pref: "cimd", want: userauth.ClientModeCIMD},
		{name: "cimd preferred but unsupported", disc: dcrOnly, resolver: public, pref: "cimd", wantErr: "does not support client id metadata"},
		{name: "cimd preferred without iss", disc: userauth.Discovery{CIMDSupported: true, RegistrationEndpoint: "x"}, resolver: public, pref: "cimd", wantErr: "iss"},

		{name: "dcr with dcr", disc: dcrOnly, resolver: private, pref: "dcr", want: userauth.ClientModeDCR},
		{name: "dcr forced although cimd is possible", disc: both, resolver: public, pref: "dcr", want: userauth.ClientModeDCR},
		{name: "dcr preferred but unsupported", disc: cimdOnly, resolver: public, pref: "dcr", wantErr: "no dynamic registration"},

		{name: "auto cimd only public", disc: cimdOnly, resolver: public, pref: "auto", want: userauth.ClientModeCIMD},
		{name: "empty preference is auto", disc: cimdOnly, resolver: public, pref: "", want: userauth.ClientModeCIMD},
		{name: "auto cimd only private", disc: cimdOnly, resolver: private, pref: "auto", wantErr: "oauth_client_metadata_url"},
		{name: "auto dcr only", disc: dcrOnly, resolver: private, pref: "auto", want: userauth.ClientModeDCR},
		{name: "auto both public prefers cimd", disc: both, resolver: public, pref: "auto", want: userauth.ClientModeCIMD},
		{name: "auto both private falls to dcr", disc: both, resolver: private, pref: "auto", want: userauth.ClientModeDCR, reason: "not publicly reachable"},
		{name: "auto neither", disc: neither, resolver: public, pref: "auto", wantErr: "neither"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := userauth.NewService(userauth.Config{PublicURL: "https://llm.example.com", Resolver: tc.resolver})
			choice, err := svc.ChooseClientMode(context.Background(), &tc.disc, tc.manual, tc.pref)
			if tc.wantErr != "" {
				if !errors.Is(err, userauth.ErrNoClientIdentity) || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want ErrNoClientIdentity containing %q", err, tc.wantErr)
				}
				if choice.Reason == "" {
					t.Error("failed choice has no reason")
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if choice.Mode != tc.want {
				t.Errorf("mode = %q, want %q", choice.Mode, tc.want)
			}
			if tc.reason != "" && !strings.Contains(choice.Reason, tc.reason) {
				t.Errorf("reason = %q, want it to contain %q", choice.Reason, tc.reason)
			}
			if wantPublic := tc.resolver == public; choice.MetadataPublic != wantPublic {
				t.Errorf("MetadataPublic = %v, want %v", choice.MetadataPublic, wantPublic)
			}
		})
	}
}

func TestChooseClientMode_NoPublicURL(t *testing.T) {
	t.Parallel()
	svc := userauth.NewService(userauth.Config{})
	d := userauth.Discovery{CIMDSupported: true, IssParameterSupported: true}
	if _, err := svc.ChooseClientMode(context.Background(), &d, "", db.OAuthClientRegistrationCIMD); !errors.Is(err, userauth.ErrNoClientIdentity) {
		t.Errorf("cimd without public url: err = %v", err)
	}
}

func TestBegin_FlagsAutomaticDecisionsThatChanged(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	p.registration = true
	e := newEnv(t, p)
	ctx := context.Background()
	srv := e.addServer("auto-cimd", "", "")
	if srv.OAuthClientMode != userauth.ClientModeCIMD || srv.OAuthClientRegistration != db.OAuthClientRegistrationAuto {
		t.Fatalf("setup: mode %q registration %q", srv.OAuthClientMode, srv.OAuthClientRegistration)
	}
	if _, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers"); err != nil {
		t.Fatalf("Begin with an unchanged decision: %v", err)
	}

	service := func(cfg userauth.Config) *userauth.Service {
		cfg.DB, cfg.EncryptionKey, cfg.HTTPClient, cfg.PublicURL = e.db, e.key, p.srv.Client(), publicURL
		return userauth.NewService(cfg)
	}

	// The document is not public any more: auto would now register dynamically.
	private := service(userauth.Config{Resolver: &countingResolver{addrs: []string{"192.168.178.10"}}})
	_, err := private.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers")
	if !errors.Is(err, userauth.ErrClientRegistrationChanged) || !errors.Is(err, userauth.ErrServerNotReady) {
		t.Errorf("Begin with a document that went private: err = %v, want ErrClientRegistrationChanged", err)
	}

	// The URL of the document changed: the stored client id is stale.
	moved := service(userauth.Config{
		Resolver:          publicResolver{},
		ClientMetadataURL: "https://docs.example.org/voidllm.json",
	})
	if _, err = moved.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers"); !errors.Is(err, userauth.ErrClientRegistrationChanged) {
		t.Errorf("Begin with a moved document: err = %v, want ErrClientRegistrationChanged", err)
	}

	// A pinned preference does not depend on reachability, but a changed
	// document URL makes the stored client id stale all the same.
	cimd := db.OAuthClientRegistrationCIMD
	pinned, err := e.db.UpdateMCPServer(ctx, srv.ID, db.UpdateMCPServerParams{OAuthClientRegistration: &cimd})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = private.Begin(ctx, pinned, e.alice.ID, e.org.ID, "/mcp-servers"); err != nil {
		t.Errorf("Begin on a pinned cimd server with a private document: %v", err)
	}
	if _, err = moved.Begin(ctx, pinned, e.alice.ID, e.org.ID, "/mcp-servers"); !errors.Is(err, userauth.ErrClientRegistrationChanged) {
		t.Errorf("Begin on a pinned cimd server with a moved document: err = %v, want ErrClientRegistrationChanged", err)
	}
}

func TestBegin_KeepsAWorkingRegisteredClient(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.registration = true
	e := newEnv(t, p)
	ctx := context.Background()
	d, err := e.svc.Discover(ctx, p.url()+"/mcp")
	if err != nil {
		t.Fatal(err)
	}
	orgID := e.org.ID
	srv, err := e.db.CreateMCPServer(ctx, db.CreateMCPServerParams{
		Name: "dcr", Alias: "dcr", URL: p.url() + "/mcp", AuthType: mcp.AuthTypeOAuthUser, OrgID: &orgID,
		OAuthClientMode: userauth.ClientModeDCR, OAuthIssuer: d.Issuer, OAuthAuthorizationEndpoint: d.AuthorizationEndpoint,
		OAuthTokenURL: d.TokenEndpoint, OAuthResource: d.Resource, OAuthScopes: d.Scopes,
		OAuthRedirectURI: e.svc.RedirectURIFor(d.Issuer, d.IssParameterSupported),
	})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := e.svc.RegisterClient(ctx, srv.ID, d)
	if err != nil {
		t.Fatal(err)
	}
	clientID := reg.ClientID
	srv, err = e.db.UpdateMCPServer(ctx, srv.ID, db.UpdateMCPServerParams{OAuthClientID: &clientID, KeepOAuthClients: true})
	if err != nil {
		t.Fatal(err)
	}

	// The provider stops advertising registration and the document is
	// private: the registered client keeps working.
	p.registrationWithdrawn.Store(true)
	private := userauth.NewService(userauth.Config{
		DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: publicURL,
		Resolver: &countingResolver{addrs: []string{"192.168.178.10"}},
	})
	if _, err = private.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers"); err != nil {
		t.Errorf("Begin on a working registered client: %v", err)
	}
}
