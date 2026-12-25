// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package audit

import (
	"log/slog"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/pkg/sanitize"
)

// sensitiveFields lists JSON field names whose values must never be persisted
// in audit log descriptions. All keys are lowercase; redactMap normalises
// incoming field names with strings.ToLower before the lookup so that
// mixed-case variants such as "Password" or "API_KEY" are caught correctly.
// Matching is exact (not substring) to avoid false positives such as
// "max_tokens". When a field in this set is present in the request body, its
// value is replaced with the string "[REDACTED]" rather than being dropped
// entirely — so the audit trail shows that the field was sent (e.g. "password
// was changed") without exposing the value.
//
// Sources:
//   - "password":            createUserRequest, updateUserRequest (users.go)
//   - "api_key":             createModelRequest, updateModelRequest (models.go);
//     createDeploymentRequest, updateDeploymentRequest (deployments.go);
//     testConnectionRequest (models.go)
//   - "auth_token":          createMCPServerRequest, updateMCPServerRequest (mcp_servers.go)
//   - "oauth_client_secret": createMCPServerRequest, updateMCPServerRequest (mcp_servers.go)
//   - "client_secret":       ssoConfigRequest (org_sso.go)
//   - "signing_secret":      defense-in-depth for webhook signing secrets
//   - "key":                 setLicenseRequest (license.go)
//   - "license_jwt":         the settings name of the license key
//   - "authorization":       a credential sent as a body field
//   - "token":               defense-in-depth for invite tokens and similar
//     single-field token payloads
var sensitiveFields = map[string]struct{}{
	"password":          {},
	"apikey":            {},
	"authtoken":         {},
	"oauthclientsecret": {},
	"clientsecret":      {},
	"signingsecret":     {},
	"key":               {},
	"token":             {},
	"licensejwt":        {},
	"authorization":     {},
}

// resourceLicense is the resource type of a license key change. Nothing of its
// request body is recorded.
const resourceLicense = "license"

// normalizeResourceType maps plural URL path segments to their canonical
// resource type names used in audit events.
var normalizeResourceType = map[string]string{
	"orgs":             "org",
	"teams":            "team",
	"users":            "user",
	"keys":             "key",
	"models":           "model",
	"deployments":      "deployment",
	"license":          resourceLicense,
	"members":          "membership",
	"service-accounts": "service_account",
	"invites":          "invite",
	"model-access":     "model_access",
	"model-aliases":    "model_alias",
	"mcp-servers":      "mcp_server",
	"mcp-access":       "mcp_access",
	"pii-policy":       ResourcePIIPolicy,
	"sso":              "sso_config",
	"budget-alerts":    "budget_alert",
	"settings":         "setting",
}

// verbOverrides lists path segments that represent an explicit action verb
// rather than a resource type, and maps them to the canonical action name.
var verbOverrides = map[string]string{
	"revoke":     "revoke",
	"rotate":     "rotate",
	"activate":   "activate",
	"deactivate": "deactivate",
	"login":      "login",
	"logout":     "logout",
}

// personalLocalsKey is the fiber Locals key under which a handler records that
// the request touched a personal resource (see MarkPersonal).
const personalLocalsKey = "audit_personal_resource"

// MarkPersonal tells the audit middleware that the current request created or
// changed a personal resource (a user's own MCP server). The audit event then
// records only the resource id and alias, never the request body: the URL and
// other configuration of a personal resource are private to its owner. id is
// the resource id; it is used when the route itself carries none (a create).
func MarkPersonal(c fiber.Ctx, id string) {
	c.Locals(personalLocalsKey, id)
}

// personalDescription builds the audit description of a personal resource
// request: the alias from the body when present, nothing else.
func personalDescription(body []byte) string {
	var raw map[string]any
	if len(body) == 0 || jsonx.Unmarshal(body, &raw) != nil {
		return ""
	}
	alias, ok := raw["alias"].(string)
	if !ok || alias == "" {
		return ""
	}
	out, err := jsonx.Marshal(map[string]string{"alias": alias})
	if err != nil {
		return ""
	}
	return string(out)
}

// orgLocalsKey is the fiber Locals key under which a handler records the
// organization the request changed (see SetOrg).
const orgLocalsKey = "audit_org"

// SetOrg tells the audit middleware which organization the current request
// changed. A handler calls it when the route has no org_id parameter and the
// resource belongs to an organization. An empty orgID means none.
func SetOrg(c fiber.Ctx, orgID string) {
	c.Locals(orgLocalsKey, orgID)
}

// changedOrg returns the organization the request changed, as set by SetOrg or
// else by the org_id of the route. It is empty for changes that belong to no
// organization, such as accounts, licenses and global settings, which only
// system admins can read. It is never taken from the caller's key: the caller
// may act in another organization.
func changedOrg(c fiber.Ctx) string {
	if orgID, ok := c.Locals(orgLocalsKey).(string); ok {
		return orgID
	}
	return c.Params("org_id")
}

// Actor returns how an audit event identifies the caller behind keyInfo: the
// service account or user the key belongs to, or else the key itself. All
// results are empty for a nil keyInfo.
func Actor(keyInfo *auth.KeyInfo) (actorID, actorType, actorKeyID string) {
	if keyInfo == nil {
		return "", "", ""
	}
	switch {
	case keyInfo.ServiceAccountID != "":
		return keyInfo.ServiceAccountID, "service_account", keyInfo.ID
	case keyInfo.UserID != "":
		return keyInfo.UserID, "user", keyInfo.ID
	default:
		return keyInfo.ID, "key", keyInfo.ID
	}
}

// Middleware returns a Fiber handler that records audit events for admin API
// mutations. It runs AFTER the downstream handler via c.Next() so that the
// HTTP status code is available. Only successful (2xx) mutation requests
// (POST, PUT, PATCH, DELETE) are logged. GET, OPTIONS, and HEAD are skipped.
func Middleware(logger *Logger) fiber.Handler {
	return func(c fiber.Ctx) error {
		err := c.Next()

		// Only audit mutation methods.
		method := c.Method()
		if method == fiber.MethodGet || method == fiber.MethodOptions || method == fiber.MethodHead {
			return err
		}

		// If the handler returned an error, do not log as successful.
		if err != nil {
			return err
		}

		// Only audit successful responses.
		status := c.Response().StatusCode()
		if status < 200 || status >= 300 {
			return err
		}

		action, resourceType, resourceID := parseRoute(c)
		if resourceType == "" {
			return err
		}

		keyInfo := auth.KeyInfoFromCtx(c)

		actorID, actorType, actorKeyID := Actor(keyInfo)

		// The body of a PII policy write holds the term lists, so it is never
		// read for the description: piiPolicyEvent supplies it below. A license
		// write is recorded without any description.
		var description string
		if resourceType != ResourcePIIPolicy && resourceType != resourceLicense {
			description = buildDescriptionFor(resourceType, c.Body())
		}
		if personalID, ok := c.Locals(personalLocalsKey).(string); ok {
			description = personalDescription(c.Body())
			if resourceID == "" {
				resourceID = personalID
			}
		}

		event := Event{
			Timestamp:    time.Now().UTC(),
			OrgID:        changedOrg(c),
			ActorID:      actorID,
			ActorType:    actorType,
			ActorKeyID:   actorKeyID,
			Action:       action,
			ResourceType: resourceType,
			ResourceID:   resourceID,
			Description:  description,
			IPAddress:    auth.ClientIP(c),
			StatusCode:   status,
			RequestID:    apierror.RequestIDFromCtx(c),
		}
		if resourceType == ResourcePIIPolicy {
			if changeErr := piiPolicyEvent(c, &event); changeErr != nil {
				logger.log.LogAttrs(c.Context(), slog.LevelWarn, "audit: pii policy write not recorded",
					slog.String("action", event.Action),
					slog.String("actor_id", event.ActorID),
					slog.String("error", changeErr.Error()),
				)
				return err
			}
		}
		logger.Log(event)

		return err
	}
}

// parseRoute derives the action, resource type, and resource ID from the
// matched Fiber route pattern. It strips the /api/v1/ prefix then inspects
// the remaining path segments.
//
// Verb-override segments (revoke, activate, deactivate, login, logout)
// take precedence over the HTTP method. Otherwise the action is inferred from
// the HTTP method: POST→create, PUT/PATCH→update, DELETE→delete.
//
// The resource type is the last non-parameter segment, normalized via
// normalizeResourceType. The resource ID is the value of the last path
// parameter, or empty for create actions (POST without a resource-specific ID
// in the final position).
func parseRoute(c fiber.Ctx) (action, resourceType, resourceID string) {
	routePath := c.Route().Path

	// MCP endpoints carry opaque JSON-RPC payloads that do not map to the
	// admin resource/action taxonomy. Skip them entirely.
	if strings.HasPrefix(routePath, "/api/v1/mcp/") {
		return "", "", ""
	}

	// Per-user MCP OAuth sign-in routes (connect, disconnect, discovery, check)
	// are not audited by route: the service reports connect, disconnect and
	// refresh failure itself, with identifiers only, so nothing about a
	// sign-in is derived from a request path or body here.
	if strings.Contains(routePath, "/oauth/") || strings.HasSuffix(routePath, "/oauth-check") {
		return "", "", ""
	}

	// The playground tunnel forwards LLM requests whose bodies may carry
	// prompts and attached files. Nothing about them is ever audited: the
	// prefix is skipped explicitly so that a future route or resource-name
	// change under /api/v1/playground/ can never start recording a request
	// body (see buildDescription).
	if strings.HasPrefix(routePath, "/api/v1/playground/") {
		return "", "", ""
	}

	// Strip the /api/v1 prefix.
	trimmed := strings.TrimPrefix(routePath, "/api/v1")
	if trimmed == routePath {
		// Route is not under /api/v1 — not an admin route.
		return "", "", ""
	}
	trimmed = strings.TrimPrefix(trimmed, "/")
	if trimmed == "" {
		return "", "", ""
	}

	segments := strings.Split(trimmed, "/")

	// Walk segments to find verb override, last resource segment, and last param.
	// lastSegmentWasParam tracks whether the most recently processed segment was
	// a route parameter. This is used to avoid treating an org_id as the
	// resourceID for collection-level routes such as PUT /orgs/:org_id/model-access.
	var lastResource string
	var lastParam string
	var lastSegmentWasParam bool
	var verbAction string

	for _, seg := range segments {
		if seg == "" {
			continue
		}
		if strings.HasPrefix(seg, ":") {
			lastParam = c.Params(strings.TrimPrefix(seg, ":"))
			lastSegmentWasParam = true
			continue
		}
		if v, ok := verbOverrides[seg]; ok {
			verbAction = v
			// The segment before this verb is the resource type.
			// lastResource already holds it from the previous iteration.
			break
		}
		lastResource = seg
		lastSegmentWasParam = false
	}

	if lastResource == "" {
		return "", "", ""
	}

	normalized, ok := normalizeResourceType[lastResource]
	if !ok {
		return "", "", ""
	}
	resourceType = normalized

	// Determine action.
	if verbAction != "" {
		action = verbAction
	} else {
		switch c.Method() {
		case fiber.MethodPost:
			action = "create"
		case fiber.MethodPut, fiber.MethodPatch:
			action = "update"
		case fiber.MethodDelete:
			action = "delete"
		default:
			action = strings.ToLower(c.Method())
		}
	}

	// Resource ID: for create actions (POST to a collection), the response body
	// carries the new ID but it is not available here — leave it empty. For all
	// other mutations the last route parameter is the resource ID, but only when
	// the final meaningful segment was a parameter (not a resource-type segment).
	// This prevents collection-level routes like PUT /orgs/:org_id/model-access
	// from incorrectly using org_id as the resourceID.
	if action != "create" && lastParam != "" && lastSegmentWasParam {
		resourceID = lastParam
	}

	return action, resourceType, resourceID
}

// redactedValue is the JSON literal substituted for any sensitive field value.
const redactedValue = `"[REDACTED]"`

// resourceSensitiveFields lists field names that are sensitive only on
// requests for one resource type, in the form of fieldName. The destination
// "url" of a budget alert channel embeds credentials in its path (Slack and
// Teams webhook URLs), so nothing of it is kept.
var resourceSensitiveFields = map[string]map[string]struct{}{
	"budget_alert": {"url": {}},
}

// fieldName folds the spelling variants of a JSON field name (base_url,
// baseUrl, Base-URL) to one form.
func fieldName(k string) string {
	return strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(k))
}

// isURLField reports whether the field, in the form of fieldName, holds a URL.
// Such a URL may carry a credential in its user info, path or query.
func isURLField(name string) bool {
	for _, suffix := range []string{"url", "urls", "uri", "uris", "endpoint", "issuer"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// urlOrigins reduces the value of a URL field to scheme, host and port. A
// value that cannot be reduced is redacted.
//
// any is required for the same reason as in redactMap.
func urlOrigins(v any) any {
	switch value := v.(type) {
	case nil, bool:
		return value
	case string:
		if origin := sanitize.URL(value); origin != "" {
			return origin
		}
	case []any:
		out := make([]any, len(value))
		for i := range value {
			out[i] = urlOrigins(value[i])
		}
		return out
	}
	return jsonx.RawMessage(redactedValue)
}

// buildDescriptionFor is buildDescription with the resource-specific
// sensitive fields redacted as well.
func buildDescriptionFor(resourceType string, body []byte) string {
	return describeBody(body, resourceSensitiveFields[resourceType])
}

// buildDescription creates a compact JSON representation of the request body
// fields that were sent. This shows exactly what the caller changed without
// requiring a pre-change DB read. Null and empty string fields are omitted;
// false and 0 are recorded, since "switched off" and "unlimited" are changes.
// URL fields (see isURLField) are reduced to scheme, host and port.
// Sensitive field values (see sensitiveFields) are replaced with "[REDACTED]"
// rather than being dropped — the audit trail records that the field was
// present without exposing the secret. Redaction is applied recursively into
// nested objects and into objects contained in arrays.
// The result is stored as the audit event description.
func buildDescription(body []byte) string {
	return describeBody(body, nil)
}

// describeBody implements buildDescription; extra names further sensitive
// fields.
func describeBody(body []byte, extra map[string]struct{}) string {
	if len(body) == 0 {
		return ""
	}
	// any is intentional here: jsonx.Unmarshal of an arbitrary JSON document
	// into interface{} is the standard approach for schema-agnostic traversal.
	// The alternative — operating purely on RawMessage bytes — would require a
	// custom JSON tokeniser and is not meaningfully safer.
	var raw map[string]any
	if jsonx.Unmarshal(body, &raw) != nil {
		return ""
	}
	clean := redactMap(raw, extra)
	if len(clean) == 0 {
		return ""
	}
	out, err := jsonx.Marshal(clean)
	if err != nil {
		return ""
	}
	return string(out)
}

// redactMap processes a JSON object map: it drops null and empty string fields for
// non-sensitive keys, replaces sensitive key values with redactedValue, and
// recurses into nested objects and arrays of objects.
//
// The return type is map[string]any. any is required here because the values
// may be strings, numbers, booleans, nested maps, or slices — all originating
// from jsonx.Unmarshal into interface{}.
func redactMap(m map[string]any, extra map[string]struct{}) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		name := fieldName(k)
		_, sensitive := sensitiveFields[name]
		if _, scoped := extra[name]; sensitive || scoped {
			// Always include sensitive fields, but replace their value so the
			// audit trail shows the field was present (e.g. "password changed").
			out[k] = jsonx.RawMessage(redactedValue)
			continue
		}
		if isEmptyValue(v) {
			continue
		}
		if isURLField(name) {
			out[k] = urlOrigins(v)
			continue
		}
		if rec, ok := redactValue(v, extra); ok {
			out[k] = rec
		}
	}
	return out
}

// redactValue applies redactMap to every object in v, at any depth of objects
// and arrays. It reports false for an object nothing is left of. Scalars are
// returned as they are.
//
// any is the natural type produced by jsonx.Unmarshal for JSON values.
func redactValue(v any, extra map[string]struct{}) (any, bool) {
	switch value := v.(type) {
	case map[string]any:
		rec := redactMap(value, extra)
		return rec, len(rec) > 0
	case []any:
		out := make([]any, len(value))
		for i := range value {
			out[i], _ = redactValue(value[i], extra)
		}
		return out, true
	}
	return v, true
}

// isEmptyValue reports whether v is null or the empty string, which the audit
// description omits.
//
// any is the natural type produced by jsonx.Unmarshal for JSON values.
func isEmptyValue(v any) bool {
	return v == nil || v == ""
}
