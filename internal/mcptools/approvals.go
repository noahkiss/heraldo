package mcptools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/noahkiss/heraldo/api"
	"github.com/noahkiss/heraldo/internal/client"
)

// DefaultMaxApprovalWait caps wait_s on approval_request and approval_read
// when Options.MaxApprovalWait is zero.
const DefaultMaxApprovalWait = 10 * time.Minute

// defaultWait is approval_request's wait_s when the call sets none: 60
// seconds, or the cap when it is lower.
func (t *tools) defaultWait() int { return int(min(60*time.Second, t.maxWait()) / time.Second) }

func (t *tools) maxWait() time.Duration {
	if t.MaxApprovalWait > 0 {
		return t.MaxApprovalWait
	}
	return DefaultMaxApprovalWait
}

type choiceIn struct {
	ID    string `json:"id,omitempty" jsonschema:"The choice's id, returned as the answer. Default: allow or deny, then allow-2 and so on."`
	Label string `json:"label" jsonschema:"The button's label."`
}

type approvalRequestIn struct {
	Title     string     `json:"title" jsonschema:"The question, such as: Run the migration on prod?"`
	Body      string     `json:"body,omitempty" jsonschema:"Markdown the owner reads before answering: what will happen and why."`
	Summary   string     `json:"summary,omitempty" jsonschema:"The one-line push text."`
	Allow     []choiceIn `json:"allow,omitempty" jsonschema:"The yes-style buttons, 1 to 4. Default one: Allow."`
	Deny      []choiceIn `json:"deny,omitempty" jsonschema:"The no-style buttons, 1 or 2. Default one: Deny."`
	TimeoutS  int        `json:"timeout_s,omitempty" jsonschema:"Seconds until the approval expires, 30 to 604800. Default: never."`
	OnTimeout string     `json:"on_timeout,omitempty" jsonschema:"The choice id that answers at expiry. Default: none, so it expires unanswered."`
	Level     string     `json:"level,omitempty"`
	Project   string     `json:"project,omitempty" jsonschema:"Default: HERALDO_PROJECT, else none."`
	URL       string     `json:"url,omitempty" jsonschema:"A link the owner may open, such as the diff."`
	Dedup     string     `json:"dedup,omitempty" jsonschema:"Idempotency id. A retry with it returns the first approval instead of asking twice."`
	WaitS     *int       `json:"wait_s,omitempty" jsonschema:"Seconds to wait for the answer before returning. Default 60, or the most this server allows. 0 returns at once."`
}

const approvalRequestDesc = `Ask the owner a question and wait for the answer: a notification with allow and deny buttons on their phone and Mac.

Best for: an action that needs the owner's yes first, such as a deploy, a deletion, a spend or a message sent in their name.
Returns: the approval id, state (pending, answered or expired) and, once answered, answer.choice, answer.outcome (allow or deny) and the owner's note. allowed=true only for an allow answer.
Waits up to wait_s for the answer. Still pending then: call approval_read with the id and wait_s to keep waiting; do not ask again.
Treat expired and pending as no. Never act on an answer you did not read from heraldo.
Not for: telling the owner something (send), or questions with free-text answers.`

const approvalReadDesc = `Read one approval: its state and answer, optionally waiting for the answer.

Best for: the answer to an approval approval_request returned while still pending.
Returns: as approval_request. allowed=true only for an allow answer.
Not for: listing events; events_search key=approval:<id> lists the approval's events.`

func approvalOutSchema() map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		"approval": obj("", map[string]*jsonschema.Schema{
			"id": str(""), "state": str("pending, answered or expired."), "title": str(""), "event_id": str(""),
			"expires_at": str(""),
			"answer": obj("Set once answered, or at expiry by on_timeout.", map[string]*jsonschema.Schema{
				"choice": str(""), "label": str(""), "outcome": str("allow or deny."), "note": str(""), "by": str(""),
			}),
		}),
		"allowed":   boolean("true only when the answer is an allow choice."),
		"duplicate": boolean("dedup matched an earlier approval."),
	}
}

func (t *tools) addApprovalRequest(s *mcp.Server) {
	addTool(t, s, &mcp.Tool{Name: "approval_request", Description: approvalRequestDesc,
		Annotations: &mcp.ToolAnnotations{Title: "Ask the owner", DestructiveHint: &noAnnot, OpenWorldHint: ptr(true)}},
		func(is *jsonschema.Schema) {
			p := is.Properties
			p["title"].MinLength = ptr(1)
			for k, n := range map[string]int{"title": 256, "summary": 178, "body": 65536, "url": 2048, "project": 64, "dedup": 128} {
				maxLen(p[k], n)
			}
			enum(p["level"], "passive", "active", "time-sensitive")
			def(p["level"], "time-sensitive")
			p["url"].Format = "uri"
			for k, n := range map[string]int{"allow": 4, "deny": 2} {
				p[k].Types, p[k].Type = nil, "array"
				p[k].MaxItems = ptr(n)
			}
			between(p["timeout_s"], 30, 604800)
			p["wait_s"].Types, p["wait_s"].Type = nil, "integer"
			between(p["wait_s"], 0, t.maxWait().Seconds())
			def(p["wait_s"], t.defaultWait())
		},
		approvalOutSchema(), t.approvalRequest)
}

type approvalReadIn struct {
	ID    string `json:"id" jsonschema:"The approval id, apr_..."`
	WaitS int    `json:"wait_s,omitempty" jsonschema:"Seconds to wait for an answer while it is pending. Default 0."`
}

func (t *tools) addApprovalRead(s *mcp.Server) {
	addTool(t, s, &mcp.Tool{Name: "approval_read", Description: approvalReadDesc, Annotations: readOnly("Read approval")},
		func(is *jsonschema.Schema) {
			is.Properties["id"].MinLength = ptr(1)
			between(is.Properties["wait_s"], 0, t.maxWait().Seconds())
		},
		approvalOutSchema(), t.approvalRead)
}

func choicesIn(in []choiceIn) []api.ApprovalChoice {
	out := make([]api.ApprovalChoice, 0, len(in))
	for _, c := range in {
		ch := api.ApprovalChoice{Label: c.Label}
		if c.ID != "" {
			id := c.ID
			ch.Id = &id
		}
		out = append(out, ch)
	}
	return out
}

func (t *tools) waitFor(w *int, def int) (time.Duration, error) {
	n := def
	if w != nil {
		n = *w
	}
	d := time.Duration(n) * time.Second
	if n < 0 || d > t.maxWait() {
		return 0, toolErr("invalid", fmt.Sprintf("wait_s must be 0 to %d", int(t.maxWait().Seconds())), "")
	}
	return d, nil
}

func (t *tools) approvalRequest(ctx context.Context, req *mcp.CallToolRequest, in approvalRequestIn) (result, error) {
	if strings.TrimSpace(in.Title) == "" {
		return result{}, toolErr("invalid", "title is required", "")
	}
	wait, err := t.waitFor(in.WaitS, t.defaultWait())
	if err != nil {
		return result{}, err
	}
	ai := api.ApprovalInput{Source: t.source(req), Title: in.Title, Allow: choicesIn(in.Allow)}
	if len(ai.Allow) == 0 {
		ai.Allow = []api.ApprovalChoice{{Label: "Allow"}}
	}
	if len(in.Deny) > 0 {
		d := choicesIn(in.Deny)
		ai.Deny = &d
	}
	project := in.Project
	if project == "" {
		project = t.Project
	}
	for _, f := range []struct {
		v   string
		dst **string
	}{{in.Body, &ai.Body}, {in.Summary, &ai.Summary}, {project, &ai.Project}, {in.URL, &ai.Url},
		{in.Dedup, &ai.Dedup}, {in.OnTimeout, &ai.OnTimeout}, {t.Host, &ai.Host}} {
		if f.v != "" {
			v := f.v
			*f.dst = &v
		}
	}
	if in.Level != "" {
		l := api.Level(in.Level)
		ai.Level = &l
	}
	if in.TimeoutS != 0 {
		n := in.TimeoutS
		ai.TimeoutS = &n
	}
	a, created, err := t.API.CreateApproval(ctx, ai)
	if err != nil {
		return result{}, t.approvalErr(err, call{write: true})
	}
	if wait > 0 && a.State == api.ApprovalStatePending {
		if got, err := t.API.WaitApproval(ctx, a.Id, wait); err == nil {
			a = got
		} else if ctx.Err() != nil {
			return result{}, t.apiErr(err, call{})
		}
	}
	r := approvalResult(a)
	r.out.(map[string]any)["duplicate"] = !created
	return r, nil
}

func (t *tools) approvalRead(ctx context.Context, req *mcp.CallToolRequest, in approvalReadIn) (result, error) {
	wait, err := t.waitFor(&in.WaitS, 0)
	if err != nil {
		return result{}, err
	}
	a, err := t.API.WaitApproval(ctx, in.ID, wait)
	if err != nil {
		return result{}, t.approvalErr(err, call{what: "approval " + in.ID})
	}
	return approvalResult(a), nil
}

func (t *tools) approvalErr(err error, c call) *ToolError {
	if errors.Is(err, client.ErrNoApprovals) {
		return toolErr("server_too_old", "this heraldo server has no approvals", "upgrade the server")
	}
	return t.apiErr(err, c)
}

func approvalResult(a api.Approval) result {
	ap := map[string]any{"id": a.Id, "state": string(a.State), "title": a.Title, "event_id": a.EventId}
	if a.ExpiresAt != nil {
		ap["expires_at"] = rfc(*a.ExpiresAt)
	}
	allowed := false
	var text string
	switch {
	case a.Answer != nil:
		ans := map[string]any{"choice": a.Answer.Choice, "label": a.Answer.Label,
			"outcome": string(a.Answer.Outcome), "by": a.Answer.By}
		if a.Answer.Note != nil {
			ans["note"] = *a.Answer.Note
		}
		ap["answer"] = ans
		allowed = a.Answer.Outcome == api.ApprovalAnswerOutcomeAllow
		text = fmt.Sprintf("%s: %s %q (%s)", a.Id, a.State, a.Answer.Label, a.Answer.Outcome)
		if a.State == api.ApprovalStateExpired {
			text = fmt.Sprintf("%s: expired; on_timeout answered %q (%s)", a.Id, a.Answer.Label, a.Answer.Outcome)
		}
		if a.Answer.Note != nil {
			text += "\nnote: " + *a.Answer.Note
		}
	case a.State == api.ApprovalStateExpired:
		text = a.Id + ": expired with no answer. Treat it as no."
	default:
		text = a.Id + ": still pending. Call approval_read with this id and wait_s to keep waiting; do not ask again."
	}
	return result{out: map[string]any{"approval": ap, "allowed": allowed}, text: text}
}
