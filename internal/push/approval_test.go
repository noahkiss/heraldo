package push

import (
	"fmt"
	"testing"
)

func TestBuildApproval(t *testing.T) {
	const ask = `{"id":"01JBA6Y8Q2K9M3T4V5W6X7Y8Z9","ts":"2026-10-27T12:00:00Z","source":"deploy",
		"kind":"message","key":"approval:apr_01JBA6Y8Q2K9M3T4V5W6X7Y8Z9","title":"Deploy?","level":"time-sensitive",
		"approval":{"id":"apr_01JBA6Y8Q2K9M3T4V5W6X7Y8Z9","event_id":"01JBA6Y8Q2K9M3T4V5W6X7Y8Z9","state":"pending",
		"title":"Deploy?","source":"deploy","created_at":"2026-10-27T12:00:00Z",
		"allow":[{"id":"allow","label":"Ship"}%s],"deny":[{"id":"deny","label":"Hold"}]}}`
	p, h, _ := build(t, fmt.Sprintf(ask, ""), nil)
	if p.APS.Category != CategoryApproval || p.Heraldo.Approval == nil || p.Heraldo.Approval.ID != "apr_01JBA6Y8Q2K9M3T4V5W6X7Y8Z9" {
		t.Fatalf("one of each: %+v %+v", p.APS, p.Heraldo.Approval)
	}
	if a := p.Heraldo.Approval; len(a.Allow) != 1 || a.Allow[0] != (PushChoice{"allow", "Ship"}) || a.Deny[0] != (PushChoice{"deny", "Hold"}) {
		t.Fatalf("choices %+v", a)
	}
	if h.CollapseID != CollapseID("approval:apr_01JBA6Y8Q2K9M3T4V5W6X7Y8Z9") {
		t.Fatalf("collapse id %q", h.CollapseID)
	}
	p, _, _ = build(t, fmt.Sprintf(ask, `,{"id":"canary","label":"Canary"}`), nil)
	if p.APS.Category != CategoryApprovalChoose || len(p.Heraldo.Approval.Allow) != 2 {
		t.Fatalf("several: %+v", p.APS)
	}
	// An answered approval, as an outcome event carries it, keeps the event
	// category and sends no choices.
	p, _, _ = build(t, `{"id":"01JBA6Y8Q2K9M3T4V5W6X7Y8ZA","ts":"2026-10-27T12:00:00Z","source":"deploy",
		"kind":"message","key":"approval:x","level":"passive","approval":{"id":"apr_x","event_id":"e","state":"answered",
		"title":"t","source":"deploy","created_at":"2026-10-27T12:00:00Z","allow":[{"id":"allow","label":"Ship"}],
		"deny":[{"id":"deny","label":"Hold"}]}}`, nil)
	if p.APS.Category != CategoryEvent || p.Heraldo.Approval != nil {
		t.Fatalf("outcome: %+v %+v", p.APS, p.Heraldo.Approval)
	}
}
