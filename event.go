package harness

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	KindThinking  = "thinking"
	KindText      = "text"
	KindTool      = "tool"
	KindResult    = "result"
	KindError     = "error"
	KindSession   = "session"
	KindRateLimit = "rate_limit"
	KindEgress    = "egress"
	// KindSubagent marks a subagent starting or ending. Agent names it and
	// Text is "started" or how it ended.
	KindSubagent = "subagent"

	// KindUsage reports the tokens a model call added since the previous
	// usage event for the same call. Its CostUSD is a list-price estimate for
	// those tokens (zero when the model's price is unknown). Summing usage
	// events gives a running estimate while a run is in progress, but the
	// result event stays the authoritative total, so callers must not add
	// usage events to result totals. Usage follows the same token convention
	// as the backend's result event.
	KindUsage = "usage"

	lineLimit = 300
)

// Wire-protocol type values emitted by the backend CLIs. Deliberately
// separate from the Kind* event kinds above: those are harness's own public
// taxonomy and change independently of any CLI's JSON schema, so matching an
// upstream payload against them would couple two unrelated vocabularies.
const (
	wireTypeText   = "text"
	wireTypeTool   = "tool"
	wireTypeError  = "error"
	wireTypeInit   = "init"
	wireTypeResult = "result"
)

// Event is one backend-neutral item from an agent's output stream. Tool,
// CostUSD, Turns, Usage, SessionID, and RateLimit are populated only for their
// corresponding Kind. Model is set on usage events while Usage and CostUSD are
// populated on both usage and result events.
//
// A result's CostUSD is what that result added, so callers can sum it across
// the results of one invocation. SessionCostUSD is set only when the backend
// reports a cumulative session cost (Claude, or Copilot's billing checkpoint).
// When the first result of a resumed invocation also sets SessionCostUSD, its
// CostUSD still includes the earlier invocation's cost, so a caller subtracts
// the SessionCostUSD it recorded for that invocation. A resumed result without
// SessionCostUSD (Copilot with no checkpoint) carries a per-invocation estimate
// and is used unchanged.
//
// Agent is set on the events a subagent produced, to its task description, and
// is empty for the main conversation. Only the Claude backend sets it.
type Event struct {
	Kind           string
	Agent          string
	Tool           string
	Text           string
	CostUSD        float64
	SessionCostUSD float64
	Turns          int
	Usage          Usage
	Model          string
	SessionID      string
	RateLimit      *RateLimitInfo
}

// Usage is the token accounting of a result or usage event.
type Usage struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	CacheReadTokens  int `json:"cache_read_input_tokens"`
	CacheWriteTokens int `json:"cache_creation_input_tokens"`
}

// RateLimitInfo contains subscription limit status reported by a backend.
type RateLimitInfo struct {
	Status         string `json:"status"`
	OverageStatus  string `json:"overageStatus"`
	IsUsingOverage bool   `json:"isUsingOverage"`
	ResetsAt       int64  `json:"resetsAt"`
	Type           string `json:"rateLimitType"`
}

// ResetTime converts ResetsAt to UTC. It returns nil for an absent or invalid
// reset time.
func (r *RateLimitInfo) ResetTime() *time.Time {
	if r == nil || r.ResetsAt <= 0 {
		return nil
	}
	reset := time.Unix(r.ResetsAt, 0).UTC()
	return &reset
}

// Rejected reports whether the limit currently blocks requests.
func (r *RateLimitInfo) Rejected() bool {
	if r == nil {
		return false
	}
	if strings.EqualFold(r.Status, "rejected") {
		return true
	}
	// Accounts without paid overage commonly report overageStatus:"rejected".
	// It blocks a request only when the account is currently using overage.
	return r.IsUsingOverage && strings.EqualFold(r.OverageStatus, "rejected")
}

// summariseInput extracts the useful part of common tool payloads. Tool-name
// casing differs between backends, so matching is case-insensitive.
func summariseInput(tool string, raw json.RawMessage) string {
	var input map[string]any
	_ = json.Unmarshal(raw, &input)
	switch strings.ToLower(tool) {
	case "bash", "command", "shell":
		if command, _ := input["command"].(string); command != "" {
			return command
		}
	case "read", "write", "edit":
		for _, key := range []string{"file_path", "path"} {
			if path, _ := input[key].(string); path != "" {
				return path
			}
		}
	case "grep", "glob":
		if pattern, _ := input["pattern"].(string); pattern != "" {
			return pattern
		}
	}
	// Raw input stays whole so callers can redact or inspect it; FormatEvent
	// cuts the rendered line.
	return string(raw)
}

func truncate(s string) string {
	if len(s) <= lineLimit {
		return s
	}
	return s[:lineLimit] + fmt.Sprintf("... (%d chars)", len(s))
}

func formatUsageEvent(e Event) string {
	line := "[usage]"
	if e.Model != "" {
		line += " " + e.Model
	}
	return line + fmt.Sprintf(" in=%d out=%d cache_read=%d cache_write=%d cost=$%.4f",
		e.Usage.InputTokens, e.Usage.OutputTokens, e.Usage.CacheReadTokens, e.Usage.CacheWriteTokens, e.CostUSD)
}

// FormatEvent renders an event as one plain-text log line.
func FormatEvent(e Event) string {
	if e.Agent == "" {
		return formatEventBody(e)
	}
	return "[agent:" + e.Agent + "] " + formatEventBody(e)
}

func formatEventBody(e Event) string {
	switch e.Kind {
	case KindThinking:
		return "[thinking] " + truncate(e.Text)
	case KindTool:
		return fmt.Sprintf("[%s] %s", strings.ToLower(e.Tool), truncate(e.Text))
	case KindResult:
		return fmt.Sprintf("[result] cost=$%.4f turns=%d %s", e.CostUSD, e.Turns, truncate(e.Text))
	case KindUsage:
		return formatUsageEvent(e)
	case KindSession:
		return "[session] " + e.SessionID
	case KindRateLimit:
		if e.RateLimit == nil {
			return "[rate-limit]"
		}
		line := "[rate-limit] " + e.RateLimit.Type + " " + e.RateLimit.Status
		if reset := e.RateLimit.ResetTime(); reset != nil {
			line += " resets " + reset.Format("2006-01-02 15:04 UTC")
		}
		return line
	case KindEgress:
		return "[egress] " + e.Text
	case KindSubagent:
		return e.Text
	case KindError:
		return "[error] " + e.Text
	default:
		return e.Text
	}
}
