package push

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/noahkiss/heraldo/api"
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

// ask asks an approval and waits until its push is done. It returns the
// approval's id and its event's id.
func (r *rig) ask(t *testing.T, body string) (string, string) {
	t.Helper()
	rec := r.do(t, http.MethodPost, "/v1/approvals", writeTok, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("ask: %d %s", rec.Code, rec.Body)
	}
	var a api.Approval
	_ = json.Unmarshal(rec.Body.Bytes(), &a)
	r.p.Wait()
	return a.Id, a.EventId
}

// A mute never holds back an approval's push: its sender waits for the
// answer. The answer's passive event still obeys the mute.
func TestApprovalIgnoresMutes(t *testing.T) {
	r := newRig(t, 0)
	r.register(t, prodToken, "production")
	for _, m := range []string{`{"source":"agent:codex","for":"1h"}`, `{"project":"web","for":"1h"}`} {
		if rec := r.do(t, http.MethodPost, "/v1/mutes", writeTok, m); rec.Code != http.StatusCreated {
			t.Fatalf("mute: %d %s", rec.Code, rec.Body)
		}
	}
	muted := r.post(t, writeTok, `{"source":"agent:codex","project":"web","title":"muted"}`)
	if n := len(r.prod.requests()); n != 0 {
		t.Fatalf("%d pushes for the muted event", n)
	}
	if ds := r.delivery(t, muted); len(ds) != 1 || ds[0].Outcome != api.DeliveryOutcomeSkipped {
		t.Fatalf("muted delivery %+v", ds)
	}

	id, ev := r.ask(t, `{"source":"agent:codex","project":"web","title":"Deploy?","allow":[{"label":"Ship"}]}`)
	if n := len(r.prod.requests()); n != 1 {
		t.Fatalf("%d pushes, want the approval's", n)
	}
	if ds := r.delivery(t, ev); len(ds) != 1 || ds[0].Outcome != api.DeliveryOutcomeSent {
		t.Fatalf("approval delivery %+v", ds)
	}
	if got := stagesOf(r.why(t, ev)); !strings.Contains(got, "mute:pass") || !strings.Contains(got, "deliver:pass") {
		t.Fatalf("approval stages %s", got)
	}
	if rec := r.do(t, http.MethodPost, "/v1/approvals/"+id+"/answer", critTok, `{"choice":"allow"}`); rec.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", rec.Code, rec.Body)
	}
	r.p.Wait()
	if n := len(r.prod.requests()); n != 1 {
		t.Fatalf("%d pushes: the answer's event pushed through the mute", n)
	}
	var a api.Approval
	rec := r.do(t, http.MethodGet, "/v1/approvals/"+id, readTok, "")
	_ = json.Unmarshal(rec.Body.Bytes(), &a)
	if a.OutcomeEventId == nil {
		t.Fatalf("no outcome event: %s", rec.Body)
	}
	if ds := r.delivery(t, *a.OutcomeEventId); len(ds) != 1 || ds[0].Outcome != api.DeliveryOutcomeSkipped ||
		ds[0].Error == nil || !strings.HasPrefix(*ds[0].Error, "muted by mute_") {
		t.Fatalf("outcome delivery %+v", ds)
	}
}

// An approval never folds into a bundle, which would drop its category and
// buttons, and does not count in the window.
func TestApprovalNeverBundles(t *testing.T) {
	r := newRig(t, 0)
	r.register(t, prodToken, "production")
	r.view(t, `{"name":"Agents","filter":{"source":"agent:codex"},"bundle":{"window":"10m"}}`)
	r.post(t, writeTok, `{"source":"agent:codex","title":"first"}`)
	_, ev := r.ask(t, `{"source":"agent:codex","title":"Deploy?","level":"active","allow":[{"label":"Ship"}]}`)
	req, _ := lastAlert(t, r.prod)
	var p Payload
	if err := json.Unmarshal(req.Body, &p); err != nil {
		t.Fatal(err)
	}
	if p.APS.Category != CategoryApproval || req.CollapseID != CollapseID(*mustKey(t, r, ev)) {
		t.Fatalf("approval push %+v collapse %q", p.APS, req.CollapseID)
	}
	if got := stagesOf(r.why(t, ev)); !strings.Contains(got, "bundle:pass") {
		t.Fatalf("approval stages %s", got)
	}
	// The approval did not count: the next event is the window's second.
	r.post(t, writeTok, `{"source":"agent:codex","title":"second"}`)
	_, a := lastAlert(t, r.prod)
	if a.APS.Alert.Body != "2 new in Agents: second" {
		t.Fatalf("bundle after the approval %+v", a)
	}
}

func mustKey(t *testing.T, r *rig, id string) *string {
	t.Helper()
	var ev api.Event
	if err := json.Unmarshal(r.do(t, http.MethodGet, "/v1/events/"+id, readTok, "").Body.Bytes(), &ev); err != nil || ev.Key == nil {
		t.Fatalf("event %s: %v", id, err)
	}
	return ev.Key
}
