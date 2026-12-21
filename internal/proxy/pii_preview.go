package proxy

import (
	"errors"
	"sort"
	"strings"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/pii"
)

// Reasons reported by the PII preview for whether anonymization applies.
const (
	// PIIPreviewReasonOK means anonymization applies to the request.
	PIIPreviewReasonOK = "ok"
	// PIIPreviewReasonDisabled means PII anonymization is not enabled.
	PIIPreviewReasonDisabled = "pii_disabled"
	// PIIPreviewReasonModelPrivate means the destination is private and
	// anonymization is off by default for it.
	PIIPreviewReasonModelPrivate = "model_private"
	// PIIPreviewReasonFilterOff means pii_filter is explicitly false for the
	// model or deployment.
	PIIPreviewReasonFilterOff = "pii_filter_off"
)

// maxPIIPreviewReplacements caps the replacements one preview returns.
const maxPIIPreviewReplacements = 1000

// piiPreviewPath is the upstream path whose rules the preview follows: the
// playground sends chat completions.
const piiPreviewPath = "chat/completions"

// PIIPreviewRequest documents the request of the PII preview: a chat
// completion body. Only the fields the proxy anonymizes matter; the body is
// read as the proxy reads it.
type PIIPreviewRequest struct {
	// Model is the model or alias the playground would call.
	Model string `json:"model" example:"gpt-4o"`
	// Messages are the chat messages.
	Messages []PIIPreviewRequestMessage `json:"messages"`
}

// PIIPreviewRequestMessage documents one request message.
type PIIPreviewRequestMessage struct {
	// Role is the message role.
	Role string `json:"role" example:"user"`
	// Content is a string or an array of content parts.
	Content string `json:"content" example:"Mail jane@example.com"`
}

// PIIPreviewMessage is one request message as the provider would see it.
type PIIPreviewMessage struct {
	// Role is the message role as sent by the caller.
	Role string `json:"role" example:"user"`
	// Text is the message text with PII replaced by pseudonyms. For array
	// content the text parts are joined with a newline; other parts are
	// skipped.
	Text string `json:"text"`
}

// PIIPreviewReplacement describes one value that was replaced.
type PIIPreviewReplacement struct {
	// Pseudonym is the token that replaces the value.
	Pseudonym string `json:"pseudonym" example:"PII_EM_0123456789abcdef01234567"`
	// Type is the PII category of the value.
	Type string `json:"type" example:"EMAIL"`
	// Original is the first-seen original form of the value.
	Original string `json:"original" example:"jane@example.com"`
}

// PIIPreviewResponse is the answer of the PII preview endpoint.
type PIIPreviewResponse struct {
	// Applies reports whether anonymization applies to the request.
	Applies bool `json:"applies"`
	// Reason is one of ok, pii_disabled, model_private and pii_filter_off.
	Reason string `json:"reason" example:"ok"`
	// Messages holds the request messages in order with pseudonyms. It is empty
	// when anonymization does not apply.
	Messages []PIIPreviewMessage `json:"messages"`
	// Replacements lists the values replaced in Messages, in order of first
	// occurrence. It is empty when anonymization does not apply.
	Replacements []PIIPreviewReplacement `json:"replacements"`
	// Truncated is true when more replacements were found than are listed.
	Truncated bool `json:"truncated,omitempty"`
}

// piiPreviewReason explains why piiAppliesTo returned false for dep and m.
func piiPreviewReason(dep Deployment, m Model) string {
	if piiAppliesTo(dep, m) {
		return PIIPreviewReasonOK
	}
	if dep.PIIFilter != nil || m.PIIFilter != nil {
		return PIIPreviewReasonFilterOff
	}
	return PIIPreviewReasonModelPrivate
}

// PIIPreview shows what the provider would receive for a chat request without
// calling it: model, access rules and limits are resolved like Handle does, the
// PII decision is the per-hop one for the first candidate deployment, and the
// body is anonymized with the filter, rules and detectors of a real request.
//
// The response carries the caller's own text back to the caller; it is never
// logged, stored or counted, and is marked no-store. Errors use the proxy's
// codes and static messages. The handler must only be mounted on the
// authenticated playground routes.
//
// @Summary      Preview PII anonymization
// @Description  Returns the chat messages as the provider would receive them, with pseudonyms, and the list of replaced values. Nothing is sent upstream and nothing is stored. Session or key authentication, same limits and model access as the playground.
// @Tags         playground
// @Accept       json
// @Produce      json
// @Param        body  body      PIIPreviewRequest  true  "Chat completion request with model and messages"
// @Success      200   {object}  PIIPreviewResponse
// @Failure      400   {object}  apierror.SwaggerResponse
// @Failure      401   {object}  apierror.SwaggerResponse
// @Failure      403   {object}  apierror.SwaggerResponse
// @Failure      404   {object}  apierror.SwaggerResponse
// @Failure      413   {object}  apierror.SwaggerResponse
// @Failure      422   {object}  apierror.SwaggerResponse
// @Failure      429   {object}  apierror.SwaggerResponse
// @Failure      503   {object}  apierror.SwaggerResponse
// @Security     BearerAuth
// @Router       /playground/pii-preview [post]
func (p *ProxyHandler) PIIPreview(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderPragma, "no-cache")

	maxReqBody, _, _ := p.resolveEffectiveLimits()
	body, envelope, err := p.readAndValidateBody(c, maxReqBody)
	if err != nil {
		if errors.Is(err, errResponseSent) {
			return nil
		}
		return err
	}

	keyInfo := auth.KeyInfoFromCtx(c)
	if err := p.checkLimits(c, keyInfo); err != nil {
		if errors.Is(err, errResponseSent) {
			return nil
		}
		return err
	}

	model, err := p.resolveModel(c, keyInfo, envelope.Model)
	if err != nil {
		if errors.Is(err, errResponseSent) {
			return nil
		}
		return err
	}

	if p.PIIEngine == nil {
		return c.JSON(newPIIPreviewResponse(false, PIIPreviewReasonDisabled))
	}

	usable, block := p.endpointUsableModel(model, formatChat, piiPreviewPath)
	if block != nativeUsable {
		return apierror.SendProxy(c, fiber.StatusBadRequest,
			"bad_request", "endpoint not supported for this model")
	}
	model = usable

	var hasAttachments, attachmentsScanned bool
	attachmentBlocked := func(dep Deployment) bool {
		if !piiAppliesTo(dep, model) {
			return false
		}
		if !attachmentsScanned {
			hasAttachments = bodyHasAttachments(formatChat, body)
			attachmentsScanned = true
		}
		return hasAttachments
	}

	var dep Deployment
	if p.Router != nil && len(model.Deployments) > 0 {
		if kept := dropAttachmentBlocked(&model, attachmentBlocked); len(kept) == 0 {
			return apierror.SendProxy(c, fiber.StatusBadRequest,
				"attachments_not_anonymizable", attachmentsNotAnonymizableMessage)
		}
		candidates := p.Router.Pick(model)
		if len(candidates) == 0 {
			return apierror.SendProxy(c, fiber.StatusServiceUnavailable,
				"circuit_open", "upstream temporarily unavailable")
		}
		dep = candidates[0]
	} else {
		dep = singleDeployment(model)
	}

	if !piiAppliesTo(dep, model) {
		return c.JSON(newPIIPreviewResponse(false, piiPreviewReason(dep, model)))
	}
	if attachmentBlocked(dep) {
		return apierror.SendProxy(c, fiber.StatusBadRequest,
			"attachments_not_anonymizable", attachmentsNotAnonymizableMessage)
	}

	orgID := ""
	if keyInfo != nil {
		orgID = keyInfo.OrgID
	}
	filter := p.PIIEngine.NewFilter(orgID)
	anon, err := anonymizeBody(c.Context(), filter, formatChat, body)
	if err != nil {
		if errors.Is(err, pii.ErrDetectorUnavailable) {
			return apierror.SendProxy(c, fiber.StatusServiceUnavailable,
				"pii_detector_unavailable", piiDetectorUnavailableMessage)
		}
		return apierror.SendProxy(c, fiber.StatusUnprocessableEntity,
			"pii_policy", "request rejected by PII policy")
	}

	messages, err := piiPreviewMessages(anon)
	if err != nil {
		return apierror.SendProxy(c, fiber.StatusUnprocessableEntity,
			"pii_policy", "request rejected by PII policy")
	}

	resp := newPIIPreviewResponse(true, PIIPreviewReasonOK)
	resp.Messages = messages
	resp.Replacements, resp.Truncated = piiPreviewReplacements(filter.Replacements(), messages)
	return c.JSON(resp)
}

// newPIIPreviewResponse returns a response with empty, non-nil lists so they
// encode as arrays.
func newPIIPreviewResponse(applies bool, reason string) PIIPreviewResponse {
	return PIIPreviewResponse{
		Applies:      applies,
		Reason:       reason,
		Messages:     []PIIPreviewMessage{},
		Replacements: []PIIPreviewReplacement{},
	}
}

// piiPreviewMessages extracts role and text of every message of an anonymized
// chat body, keeping the order and count of the request.
func piiPreviewMessages(anon []byte) ([]PIIPreviewMessage, error) {
	var doc struct {
		Messages []struct {
			Role    string           `json:"role"`
			Content jsonx.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := jsonx.Unmarshal(anon, &doc); err != nil {
		return nil, err
	}
	out := make([]PIIPreviewMessage, 0, len(doc.Messages))
	for _, m := range doc.Messages {
		text, err := piiPreviewContentText(m.Content)
		if err != nil {
			return nil, err
		}
		out = append(out, PIIPreviewMessage{Role: m.Role, Text: text})
	}
	return out, nil
}

// piiPreviewContentText returns the text of a message content: the string
// itself, or the text parts of an array joined with a newline. Null and absent
// content yield an empty string.
func piiPreviewContentText(raw jsonx.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var s string
	if err := jsonx.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := jsonx.Unmarshal(raw, &parts); err != nil {
		return "", err
	}
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		if part.Type == "text" {
			texts = append(texts, part.Text)
		}
	}
	return strings.Join(texts, "\n"), nil
}

// piiPreviewReplacements keeps the replacements whose pseudonym occurs in the
// message texts, orders them by first occurrence and caps the list. The second
// result is true when the cap cut entries.
func piiPreviewReplacements(all []pii.Replacement, messages []PIIPreviewMessage) ([]PIIPreviewReplacement, bool) {
	texts := make([]string, len(messages))
	for i, m := range messages {
		texts[i] = m.Text
	}
	joined := strings.Join(texts, "\n")

	type found struct {
		at  int
		rep pii.Replacement
	}
	hits := make([]found, 0, len(all))
	for _, r := range all {
		if at := strings.Index(joined, r.Pseudonym); at >= 0 {
			hits = append(hits, found{at: at, rep: r})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].at != hits[j].at {
			return hits[i].at < hits[j].at
		}
		return hits[i].rep.Pseudonym < hits[j].rep.Pseudonym
	})

	truncated := len(hits) > maxPIIPreviewReplacements
	if truncated {
		hits = hits[:maxPIIPreviewReplacements]
	}
	out := make([]PIIPreviewReplacement, 0, len(hits))
	for _, h := range hits {
		out = append(out, PIIPreviewReplacement{Pseudonym: h.rep.Pseudonym, Type: h.rep.Type, Original: h.rep.Original})
	}
	return out, truncated
}
