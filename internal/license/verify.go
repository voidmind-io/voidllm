// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// ErrInvalidKey is returned by ValidateKey when the provided license JWT
// cannot be parsed, has an invalid signature, or fails any claim check.
var ErrInvalidKey = errors.New("invalid license key")

// retiredFeatureCustomRoles is a claim that issued licenses carry although no
// such feature exists. Keys with it stay valid; the claim is dropped when the
// key is read, so it is never reported.
const retiredFeatureCustomRoles = "custom_roles"

// embeddedPublicKeyHex is the hex-encoded Ed25519 public key used to verify
// license JWTs issued by voidllm.ai. The corresponding private key is held
// exclusively by the VoidMind platform and is never embedded in this binary.
const embeddedPublicKeyHex = "94893c54639c3290e38c4ecb33293e86e381b29addcf4372a5a98df7fa81a51f"

// embeddedPublicKey is decoded once at package init and reused for every Verify call.
var embeddedPublicKey = mustDecodeHexKey(embeddedPublicKeyHex)

// mustDecodeHexKey decodes a hex-encoded Ed25519 public key. It panics if the
// input is malformed, which can only happen if embeddedPublicKeyHex was edited
// incorrectly — a programming error caught at startup.
func mustDecodeHexKey(s string) ed25519.PublicKey {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic("license: invalid embedded public key hex: " + err.Error())
	}
	if len(b) != ed25519.PublicKeySize {
		panic(fmt.Sprintf("license: embedded public key is %d bytes, want %d", len(b), ed25519.PublicKeySize))
	}
	return ed25519.PublicKey(b)
}

// LicenseClaims contains the enterprise license payload embedded in the JWT.
// Exported so the CLI's generate subcommand can populate it directly.
type LicenseClaims struct {
	jwt.RegisteredClaims

	// Plan is a human-readable label for the license tier (e.g. "enterprise").
	Plan string `json:"plan"`

	// Features lists the feature name strings enabled by this license.
	// Each string must match one of the Feature* constants in features.go.
	Features []string `json:"features"`

	// MaxOrgs is the maximum number of organizations permitted. Use -1 for
	// unlimited. Defaults to CommunityMaxOrgs when omitted (zero value).
	MaxOrgs int `json:"max_orgs"`

	// MaxTeams is the maximum number of teams permitted across all
	// organizations. Use -1 for unlimited. Defaults to CommunityMaxTeams
	// when omitted (zero value).
	MaxTeams int `json:"max_teams"`

	// CustomerID is an opaque identifier for the licensed customer, used for
	// support and audit purposes.
	CustomerID string `json:"customer_id"`

	// Trial marks a time-limited trial license. Omitted for paid licenses.
	Trial bool `json:"trial,omitempty"`

	// InstanceID binds a trial license to one VoidLLM instance. When a trial
	// license carries it, only the instance with this ID accepts the key.
	InstanceID string `json:"instance_id,omitempty"`
}

// ErrTrialWrongInstance is wrapped by ErrInvalidKey errors returned for a trial
// license that is bound to a different VoidLLM instance.
var ErrTrialWrongInstance = errors.New("this trial key belongs to another VoidLLM instance")

// Verify parses and cryptographically verifies a VoidLLM enterprise license key
// without checking trial instance binding. Use VerifyForInstance wherever this
// instance's ID is known.
//
//   - If enterpriseDev is true, a devLicense is returned regardless of key.
//   - If key is empty, a communityLicense is returned.
//   - If key is a valid Ed25519-signed JWT, an enterpriseLicense is returned.
//   - On any error (parse failure, bad signature, expired), a warning is logged
//     and a communityLicense is returned so the proxy always starts.
func Verify(key string, enterpriseDev bool) License {
	return verifyLicense(key, enterpriseDev, "", false)
}

// VerifyForInstance behaves like Verify and additionally rejects (falling back
// to community) a trial license bound to an instance other than instanceID.
func VerifyForInstance(key string, enterpriseDev bool, instanceID string) License {
	return verifyLicense(key, enterpriseDev, instanceID, true)
}

func verifyLicense(key string, enterpriseDev bool, instanceID string, enforceBinding bool) License {
	if enterpriseDev {
		slog.Warn("enterprise dev mode active — all features enabled, not for production use")
		return devLicense{}
	}

	if key == "" {
		return communityLicense{}
	}

	lic, err := validateKey(key, instanceID, enforceBinding)
	if err != nil {
		slog.Warn("license verification failed, falling back to community edition",
			slog.String("error", err.Error()),
		)
		return communityLicense{}
	}
	return lic
}

// ValidateKey parses and verifies a license key, returning the resulting License
// on success or an error describing why validation failed. It does not check
// trial instance binding; use ValidateKeyForInstance where the instance ID is
// known.
//
// Unlike Verify, ValidateKey does not fall back to communityLicense on failure —
// it returns ErrInvalidKey (wrapped) so callers can distinguish a valid key from
// a rejected one. It is intended for use by the SetLicense API handler, where a
// hard error is the correct response to a bad key.
func ValidateKey(key string) (License, error) {
	return validateKey(key, "", false)
}

// ValidateKeyForInstance is ValidateKey plus trial instance binding: a trial
// license that carries an instance_id is accepted only when it equals
// instanceID. The error then wraps both ErrInvalidKey and ErrTrialWrongInstance.
func ValidateKeyForInstance(key, instanceID string) (License, error) {
	return validateKey(key, instanceID, true)
}

// KeyInfo identifies a signed license key.
type KeyInfo struct {
	// ID is the token ID (the JWT "jti" claim). Renewals of one license keep
	// it. It is empty when the key has none.
	ID string
	// ExpiresAt is when the key expires.
	ExpiresAt time.Time
	// IssuedAt is when the key was issued, or zero when it does not say.
	IssuedAt time.Time
}

// InspectKey verifies the signature and issuer of a license key and returns
// what identifies it. Unlike ValidateKey it accepts an expired key, so a
// holder of several keys of one license can tell which is the newest. It
// grants nothing: use ValidateKey to obtain a License.
func InspectKey(key string) (KeyInfo, error) {
	claims := &LicenseClaims{}
	_, err := jwt.ParseWithClaims(key, claims, verificationKey, jwt.WithoutClaimsValidation())
	if err != nil {
		return KeyInfo{}, fmt.Errorf("%w: %w", ErrInvalidKey, err)
	}
	if claims.Issuer != issuer {
		return KeyInfo{}, fmt.Errorf("%w: wrong issuer", ErrInvalidKey)
	}
	if claims.ExpiresAt == nil {
		return KeyInfo{}, fmt.Errorf("%w: missing expiry claim", ErrInvalidKey)
	}
	info := KeyInfo{ID: claims.ID, ExpiresAt: claims.ExpiresAt.Time}
	if claims.IssuedAt != nil {
		info.IssuedAt = claims.IssuedAt.Time
	}
	return info, nil
}

// issuer is the "iss" claim of every license key.
const issuer = "voidllm.ai"

// verificationKey returns the public key for a token signed with Ed25519.
func verificationKey(t *jwt.Token) (any, error) {
	if _, ok := t.Method.(*jwt.SigningMethodEd25519); !ok {
		return nil, jwt.ErrSignatureInvalid
	}
	return embeddedPublicKey, nil
}

func validateKey(key, instanceID string, enforceBinding bool) (License, error) {
	if key == "" {
		return nil, fmt.Errorf("%w: key is empty", ErrInvalidKey)
	}

	claims := &LicenseClaims{}
	token, err := jwt.ParseWithClaims(key, claims, verificationKey, jwt.WithExpirationRequired(), jwt.WithIssuer(issuer))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidKey, err)
	}

	if !token.Valid {
		return nil, fmt.Errorf("%w: token validation failed", ErrInvalidKey)
	}

	if claims.ExpiresAt == nil {
		return nil, fmt.Errorf("%w: missing expiry claim", ErrInvalidKey)
	}
	expiresAt := claims.ExpiresAt.Time

	if enforceBinding && claims.Trial && claims.InstanceID != "" && claims.InstanceID != instanceID {
		return nil, fmt.Errorf("%w: %w", ErrInvalidKey, ErrTrialWrongInstance)
	}

	maxOrgs := claims.MaxOrgs
	if maxOrgs == 0 {
		maxOrgs = CommunityMaxOrgs
	}

	maxTeams := claims.MaxTeams
	if maxTeams == 0 {
		maxTeams = CommunityMaxTeams
	}

	featureList := slices.DeleteFunc(slices.Clone(claims.Features), func(f string) bool {
		return f == retiredFeatureCustomRoles
	})
	featureSet := make(map[string]struct{}, len(featureList))
	for _, f := range featureList {
		featureSet[f] = struct{}{}
	}

	lic := &enterpriseLicense{
		features:    featureSet,
		featureList: featureList,
		expiresAt:   expiresAt,
		maxOrgs:     maxOrgs,
		maxTeams:    maxTeams,
		customerID:  claims.CustomerID,
		plan:        strings.ToLower(strings.TrimSpace(claims.Plan)),
		trial:       claims.Trial,
		id:          claims.ID,
	}
	if claims.IssuedAt != nil {
		lic.issuedAt = claims.IssuedAt.Time
	}

	if !lic.Valid() {
		return nil, fmt.Errorf("%w: license has expired", ErrInvalidKey)
	}

	return lic, nil
}
