// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

// Package alerts evaluates budget thresholds and delivers budget alerts to
// per-org channels (generic webhook, Slack, Microsoft Teams). Payloads carry
// metadata only: who, which budget, how much. They never contain prompt or
// response content.
package alerts

import (
	"fmt"
	"strings"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// Channel kinds.
const (
	// KindWebhook is a generic JSON webhook, signed with HMAC-SHA256.
	KindWebhook = "webhook"
	// KindSlack is a Slack incoming webhook.
	KindSlack = "slack"
	// KindTeams is a Microsoft Teams (Workflows) incoming webhook.
	KindTeams = "teams"
)

// EventThresholdReached is the event name of the generic webhook payload.
const EventThresholdReached = "budget.threshold_reached"

// OrgRef identifies the organization an alert belongs to.
type OrgRef struct {
	// ID is the organization ID.
	ID string `json:"id"`
	// Name is the organization name.
	Name string `json:"name"`
}

// Payload is the generic webhook body of a budget alert.
type Payload struct {
	// ID is the alert's event ID, stable across retries. Receivers can use it
	// to ignore duplicates.
	ID string `json:"id"`
	// Event is always EventThresholdReached.
	Event string `json:"event"`
	// Test marks a payload sent by the channel test button.
	Test bool `json:"test"`
	// Org is the organization the budget belongs to.
	Org OrgRef `json:"org"`
	// Scope is "org", "team", "user" or "key".
	Scope string `json:"scope"`
	// ScopeID is the ID of the budgeted subject.
	ScopeID string `json:"scope_id"`
	// ScopeName is the display name of the subject.
	ScopeName string `json:"scope_name"`
	// Metric is "tokens" or "cost".
	Metric string `json:"metric"`
	// Window is "daily" or "monthly".
	Window string `json:"window"`
	// Threshold is the configured percentage that was reached.
	Threshold int `json:"threshold"`
	// Percent is the actual usage percentage.
	Percent float64 `json:"percent"`
	// Used is the usage in the window (tokens, or a decimal cost amount).
	Used string `json:"used"`
	// Limit is the budget limit, formatted like Used.
	Limit string `json:"limit"`
	// Currency is "USD" for cost values and empty for tokens.
	Currency string `json:"currency,omitempty"`
	// ResetsAt is the end of the budget window (UTC, RFC3339).
	ResetsAt string `json:"resets_at"`
	// SentAt is the time the alert was created (UTC, RFC3339).
	SentAt string `json:"sent_at"`
}

// BuildBody renders p as the request body for a channel of the given kind.
func BuildBody(kind string, p Payload) ([]byte, error) {
	switch kind {
	case KindWebhook:
		return jsonx.Marshal(p)
	case KindSlack:
		return jsonx.Marshal(slackBody(p))
	case KindTeams:
		return jsonx.Marshal(teamsBody(p))
	default:
		return nil, fmt.Errorf("unknown channel kind %q", kind)
	}
}

// maxNameRunes is the longest org or scope name shown in Slack and Teams
// messages; longer names are cut so a message stays far below the platforms'
// text limits (a Slack section allows 3000 characters).
const maxNameRunes = 200

// truncate cuts s to at most n runes, ending with an ellipsis when cut.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// headline returns the one-line human summary of an alert.
func headline(p Payload) string {
	prefix := ""
	if p.Test {
		prefix = "[Test] "
	}
	return fmt.Sprintf("%sBudget alert: %s \"%s\" reached %d%% of its %s %s budget",
		prefix, p.Scope, truncate(p.ScopeName, maxNameRunes), p.Threshold, p.Window, p.Metric)
}

// amounts returns "used of limit" with the currency appended for cost.
func amounts(p Payload) string {
	if p.Currency != "" {
		return fmt.Sprintf("%s of %s %s", p.Used, p.Limit, p.Currency)
	}
	return fmt.Sprintf("%s of %s tokens", p.Used, p.Limit)
}

// slackEscape escapes the characters Slack treats as markup in mrkdwn text.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// slackText is a Slack text object.
type slackText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// slackBlock is a Slack section block.
type slackBlock struct {
	Type string    `json:"type"`
	Text slackText `json:"text"`
}

// slackMessage is the Slack incoming webhook payload.
type slackMessage struct {
	Text   string       `json:"text"`
	Blocks []slackBlock `json:"blocks"`
}

// slackBody builds the Slack incoming webhook payload.
func slackBody(p Payload) slackMessage {
	head := slackEscape(headline(p))
	detail := fmt.Sprintf("*Usage:* %s (%.2f%%)\n*Organization:* %s\n*Resets at:* %s",
		slackEscape(amounts(p)), p.Percent, slackEscape(truncate(p.Org.Name, maxNameRunes)), slackEscape(p.ResetsAt))
	return slackMessage{
		Text: head,
		Blocks: []slackBlock{
			{Type: "section", Text: slackText{Type: "mrkdwn", Text: ":warning: *" + head + "*"}},
			{Type: "section", Text: slackText{Type: "mrkdwn", Text: detail}},
		},
	}
}

// teamsFact is a title/value pair of an Adaptive Card FactSet.
type teamsFact struct {
	Title string `json:"title"`
	Value string `json:"value"`
}

// teamsElement is an Adaptive Card body element: a TextBlock (Text and the
// styling fields) or a FactSet (Facts).
type teamsElement struct {
	Type   string      `json:"type"`
	Text   string      `json:"text,omitempty"`
	Size   string      `json:"size,omitempty"`
	Weight string      `json:"weight,omitempty"`
	Wrap   bool        `json:"wrap,omitempty"`
	Facts  []teamsFact `json:"facts,omitempty"`
}

// teamsCard is an Adaptive Card.
type teamsCard struct {
	Schema  string         `json:"$schema"`
	Type    string         `json:"type"`
	Version string         `json:"version"`
	Body    []teamsElement `json:"body"`
}

// teamsAttachment wraps a card in a message attachment.
type teamsAttachment struct {
	ContentType string `json:"contentType"`
	// ContentURL is always null; Teams Workflows expect the key.
	ContentURL *string   `json:"contentUrl"`
	Content    teamsCard `json:"content"`
}

// teamsMessage is the Teams Workflows incoming webhook payload.
type teamsMessage struct {
	Type        string            `json:"type"`
	Attachments []teamsAttachment `json:"attachments"`
}

// teamsBody builds an Adaptive Card message for Teams Workflows incoming
// webhooks.
func teamsBody(p Payload) teamsMessage {
	return teamsMessage{
		Type: "message",
		Attachments: []teamsAttachment{{
			ContentType: "application/vnd.microsoft.card.adaptive",
			Content: teamsCard{
				Schema:  "http://adaptivecards.io/schemas/adaptive-card.json",
				Type:    "AdaptiveCard",
				Version: "1.4",
				Body: []teamsElement{
					{Type: "TextBlock", Size: "Medium", Weight: "Bolder", Wrap: true, Text: headline(p)},
					{Type: "FactSet", Facts: []teamsFact{
						{Title: "Usage", Value: fmt.Sprintf("%s (%.2f%%)", amounts(p), p.Percent)},
						{Title: "Organization", Value: truncate(p.Org.Name, maxNameRunes)},
						{Title: "Resets at", Value: p.ResetsAt},
					}},
				},
			},
		}},
	}
}
