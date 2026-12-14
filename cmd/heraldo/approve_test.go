package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// answerFirstPending answers the first pending approval with choice, as
// the apps would, with a write token other than the one that asked.
func (f *fixture) answerFirstPending(choice string) {
	f.t.Helper()
	for range 100 {
		code, body := f.req(http.MethodGet, "/v1/approvals?state=pending", readTok, "")
		var l struct{ Approvals []struct{ ID string } }
		if code == http.StatusOK && json.Unmarshal([]byte(body), &l) == nil && len(l.Approvals) > 0 {
			code, body := f.req(http.MethodPost, "/v1/approvals/"+l.Approvals[0].ID+"/answer", adminTok,
				`{"choice":"`+choice+`","note":"looks fine"}`)
			if code != http.StatusOK {
				f.t.Errorf("answer: %d %s", code, body)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Error("no pending approval appeared")
}

func TestApprove(t *testing.T) {
	f := newFixture(t)
	if r := f.run("approve", "Deploy?"); r.code != approveError || !strings.Contains(r.stderr, "HERALDO_WRITE_TOKEN is not set") {
		t.Fatalf("without a write token: %+v", r)
	}
	f.env["HERALDO_WRITE_TOKEN"] = writeTok
	delete(f.env, "HERALDO_TOKEN") // a hook may hold only the write token
	if r := f.run("approve", "-h"); r.code != 2 {
		t.Fatalf("help: %+v", r)
	}
	if r := f.run("approve"); r.code != 2 {
		t.Fatalf("no title: %+v", r)
	}
	if r := f.run("approve", "--allow", "", "Deploy?"); r.code != 2 {
		t.Fatalf("empty label: %+v", r)
	}

	go f.answerFirstPending("ship")
	r := f.run("approve", "--allow", "ship=Ship it", "--deny", "Not now", "--body", "14 commits", "Deploy?")
	if r.code != 0 || r.stdout != "ship\n" || !strings.Contains(r.stderr, `answered "Ship it" (allow)`) ||
		!strings.Contains(r.stderr, "note: looks fine") {
		t.Fatalf("allow: %+v", r)
	}

	go f.answerFirstPending("deny")
	r = f.run("approve", "--json", "Drop the table?")
	if r.code != approveDeny || !strings.Contains(r.stdout, `"outcome":"deny"`) {
		t.Fatalf("deny: %+v", r)
	}

	r = f.run("approve", "--wait", "1s", "Anyone?")
	if r.code != approveNoAnswer || r.stdout != "" || !strings.Contains(r.stderr, "no answer yet") {
		t.Fatalf("no answer: %+v", r)
	}

	r = f.run("approve", "--on-timeout", "allow", "Bad?")
	if r.code != 2 || !strings.Contains(r.stderr, "on_timeout: needs timeout_s") {
		t.Fatalf("server refusal: %+v", r)
	}
}
