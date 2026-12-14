package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/noahkiss/heraldo/api"
	"github.com/noahkiss/heraldo/internal/auth"
)

func decodeInto(t *testing.T, raw []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
}

// appTok is a second write token: the apps', which answer approvals.
const appTok = "app-write-token-for-tests"

func newApprovalEnv(t *testing.T, set func(*Options)) *env {
	t.Helper()
	return newEnvWith(t, func(o *Options) {
		list := fmt.Sprintf("sender write %s\nphone read %s\nops admin %s\nbridge write %s trusted-ingest\napp write %s\n",
			auth.Hash(writeTok), auth.Hash(readTok), auth.Hash(adminTok), auth.Hash(bridgeTok), auth.Hash(appTok))
		tokens, err := auth.Parse(strings.NewReader(list), '\n')
		if err != nil {
			t.Fatal(err)
		}
		o.Tokens = tokens
		if set != nil {
			set(o)
		}
	})
}

func (e *env) ask(t *testing.T, body string) api.Approval {
	t.Helper()
	rec := e.do(t, http.MethodPost, "/v1/approvals", writeTok, []byte(body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	return decode[api.Approval](t, rec)
}

func (e *env) answer(t *testing.T, id, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	return e.do(t, http.MethodPost, "/v1/approvals/"+id+"/answer", token, []byte(body))
}

func (e *env) approval(t *testing.T, id, token string) api.Approval {
	t.Helper()
	rec := e.do(t, http.MethodGet, "/v1/approvals/"+id, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get: %d %s", rec.Code, rec.Body)
	}
	return decode[api.Approval](t, rec)
}

func (e *env) event(t *testing.T, id string) []byte {
	t.Helper()
	rec := e.do(t, http.MethodGet, "/v1/events/"+id, readTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("event: %d %s", rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

func TestApprovalCreate(t *testing.T) {
	e := newApprovalEnv(t, nil)
	a := e.ask(t, `{"source":"deploy","title":"Deploy web-1?","body":"14 commits","project":"Web",
		"allow":[{"label":"Deploy"},{"id":"canary","label":"Canary only"}]}`)
	if !strings.HasPrefix(a.Id, "apr_") || a.State != api.ApprovalStatePending || a.Title != "Deploy web-1?" {
		t.Fatalf("approval %+v", a)
	}
	if *a.Allow[0].Id != "allow" || *a.Allow[1].Id != "canary" || len(a.Deny) != 1 ||
		*a.Deny[0].Id != "deny" || a.Deny[0].Label != "Deny" {
		t.Fatalf("choices %+v %+v", a.Allow, a.Deny)
	}
	if a.ExpiresAt != nil || a.Project == nil || *a.Project != "web" {
		t.Fatalf("expiry %v, project %v", a.ExpiresAt, a.Project)
	}
	raw := e.event(t, a.EventId)
	checkStored(t, storedSchema(t), raw)
	var ev api.Event
	decodeInto(t, raw, &ev)
	if ev.Kind != api.KindMessage || ev.Key == nil || *ev.Key != "approval:"+a.Id ||
		ev.Level == nil || *ev.Level != api.LevelTimeSensitive || ev.Approval == nil || ev.Approval.Id != a.Id {
		t.Fatalf("event %s", raw)
	}
	// The list holds it, pending.
	l := decode[api.ApprovalList](t, e.do(t, http.MethodGet, "/v1/approvals?state=pending", readTok, nil))
	if len(l.Approvals) != 1 || l.Approvals[0].Id != a.Id {
		t.Fatalf("list %+v", l)
	}
}

func TestApprovalCreateRefuses(t *testing.T) {
	e := newApprovalEnv(t, nil)
	for _, body := range []string{
		`{"source":"s","title":"t"}`,
		`{"source":"s","title":"t","allow":[]}`,
		`{"source":"s","title":"t","allow":[{"label":""}]}`,
		`{"source":"s","title":"t","allow":[{"id":"Bad Id","label":"x"}]}`,
		`{"source":"s","title":"t","allow":[{"id":"deny","label":"x"}]}`,
		`{"source":"s","title":"t","allow":[{"label":"1"},{"label":"2"},{"label":"3"},{"label":"4"},{"label":"5"}]}`,
		`{"source":"s","title":"t","allow":[{"label":"x"}],"deny":[{"label":"a"},{"label":"b"},{"label":"c"}]}`,
		`{"source":"s","title":"t","allow":[{"label":"x"}],"on_timeout":"deny"}`,
		`{"source":"s","title":"t","allow":[{"label":"x"}],"timeout_s":60,"on_timeout":"nope"}`,
		`{"source":"s","title":"t","allow":[{"label":"x"}],"timeout_s":5}`,
		`{"source":"s","title":"t","allow":[{"label":"x"}],"kind":"incident"}`,
		`{"source":"s","title":"t","allow":[{"label":"x"}],"level":"loud"}`,
	} {
		if rec := e.do(t, http.MethodPost, "/v1/approvals", writeTok, []byte(body)); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := e.do(t, http.MethodPost, "/v1/approvals", readTok, []byte(`{"source":"s","title":"t","allow":[{"label":"x"}]}`)); rec.Code != http.StatusForbidden {
		t.Errorf("read token: %d", rec.Code)
	}
}

func TestApprovalAnswer(t *testing.T) {
	e := newApprovalEnv(t, nil)
	a := e.ask(t, `{"source":"deploy","title":"Deploy?","allow":[{"label":"Ship it"}],"deny":[{"id":"no","label":"Not now"}]}`)
	// The token that asked may not answer.
	if rec := e.answer(t, a.Id, writeTok, `{"choice":"allow"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("self answer: %d %s", rec.Code, rec.Body)
	}
	if rec := e.answer(t, a.Id, bridgeTok, `{"choice":"allow"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("sender credential: %d", rec.Code)
	}
	if rec := e.answer(t, a.Id, readTok, `{"choice":"allow"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("read token: %d", rec.Code)
	}
	if rec := e.answer(t, a.Id, appTok, `{"choice":"maybe"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown choice: %d", rec.Code)
	}
	if rec := e.answer(t, "apr_nope", appTok, `{"choice":"no"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown approval: %d", rec.Code)
	}
	e.clock.add(time.Minute)
	rec := e.answer(t, a.Id, appTok, `{"choice":"no","note":"after the freeze"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", rec.Code, rec.Body)
	}
	got := decode[api.Approval](t, rec)
	if got.State != api.ApprovalStateAnswered || got.Answer == nil || got.Answer.Choice != "no" ||
		got.Answer.Outcome != api.ApprovalAnswerOutcomeDeny || got.Answer.Label != "Not now" ||
		got.Answer.By != "app" || got.Answer.Note == nil || *got.Answer.Note != "after the freeze" ||
		got.OutcomeEventId == nil {
		t.Fatalf("answered %+v %+v", got, got.Answer)
	}
	// Final: a second answer is refused.
	if rec := e.answer(t, a.Id, adminTok, `{"choice":"allow"}`); rec.Code != http.StatusConflict {
		t.Fatalf("second answer: %d %s", rec.Code, rec.Body)
	}
	// The asking event shows the outcome; the outcome event is passive on
	// the same key, with the note as body.
	var ask, out api.Event
	decodeInto(t, e.event(t, a.EventId), &ask)
	if ask.Approval == nil || ask.Approval.State != api.ApprovalStateAnswered {
		t.Fatalf("asking event %+v", ask.Approval)
	}
	raw := e.event(t, *got.OutcomeEventId)
	checkStored(t, storedSchema(t), raw)
	decodeInto(t, raw, &out)
	if *out.Key != *ask.Key || *out.Level != api.LevelPassive || *out.Title != "Not now: Deploy?" ||
		*out.Body != "after the freeze" || out.Approval == nil || out.Approval.Answer == nil {
		t.Fatalf("outcome %s", raw)
	}
	// The sender reads its own approval with its write token.
	if a2 := e.approval(t, a.Id, writeTok); a2.State != api.ApprovalStateAnswered {
		t.Fatalf("sender read %+v", a2)
	}
}

func TestApprovalReadScope(t *testing.T) {
	e := newApprovalEnv(t, nil)
	a := e.ask(t, `{"source":"s","title":"t","allow":[{"label":"x"}]}`)
	for tok, want := range map[string]int{writeTok: 200, readTok: 200, adminTok: 200, appTok: 404, "": 401} {
		if rec := e.do(t, http.MethodGet, "/v1/approvals/"+a.Id, tok, nil); rec.Code != want {
			t.Errorf("token %q: %d, want %d", tok, rec.Code, want)
		}
	}
	if rec := e.do(t, http.MethodGet, "/v1/approvals", writeTok, nil); rec.Code != http.StatusForbidden {
		t.Errorf("list with write: %d", rec.Code)
	}
	if rec := e.do(t, http.MethodGet, "/v1/approvals/"+a.Id+"?wait=121", readTok, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("wait too long: %d", rec.Code)
	}
}

func TestApprovalExpiry(t *testing.T) {
	e := newApprovalEnv(t, nil)
	plain := e.ask(t, `{"source":"s","title":"Plain","allow":[{"label":"Yes"}],"timeout_s":60}`)
	dflt := e.ask(t, `{"source":"s","title":"Default","allow":[{"label":"Yes"}],"timeout_s":120,"on_timeout":"deny"}`)
	if plain.ExpiresAt == nil || !plain.ExpiresAt.Equal(e.clock.now().Add(time.Minute)) {
		t.Fatalf("expires_at %v", plain.ExpiresAt)
	}
	e.clock.add(61 * time.Second)
	// Past its expiry, an answer is refused even before the sweep runs.
	if rec := e.answer(t, plain.Id, appTok, `{"choice":"allow"}`); rec.Code != http.StatusConflict {
		t.Fatalf("late answer: %d %s", rec.Code, rec.Body)
	}
	got := e.approval(t, plain.Id, readTok)
	if got.State != api.ApprovalStateExpired || got.Answer != nil || got.OutcomeEventId == nil {
		t.Fatalf("expired %+v", got)
	}
	var out api.Event
	decodeInto(t, e.event(t, *got.OutcomeEventId), &out)
	if *out.Title != "Expired: Plain" {
		t.Fatalf("outcome title %q", *out.Title)
	}
	if d := e.approval(t, dflt.Id, readTok); d.State != api.ApprovalStatePending {
		t.Fatalf("not yet expired: %+v", d)
	}
	e.clock.add(time.Minute)
	srv := e.h.(*Server)
	srv.s.expireApprovals(t.Context())
	d := e.approval(t, dflt.Id, readTok)
	if d.State != api.ApprovalStateExpired || d.Answer == nil || d.Answer.Choice != "deny" ||
		d.Answer.Outcome != api.ApprovalAnswerOutcomeDeny || d.Answer.By != "timeout" {
		t.Fatalf("default %+v %+v", d, d.Answer)
	}
	decodeInto(t, e.event(t, *d.OutcomeEventId), &out)
	if *out.Title != "Deny (timed out): Default" {
		t.Fatalf("default outcome title %q", *out.Title)
	}
	// One outcome event each, even when the sweep runs again.
	srv.s.retryOutcomes(t.Context())
	srv.s.expireApprovals(t.Context())
	p := decode[page](t, e.do(t, http.MethodGet, "/v1/events?key=approval:"+dflt.Id, readTok, nil))
	if len(p.Events) != 2 {
		t.Fatalf("events of the key: %d", len(p.Events))
	}
}

func TestApprovalWait(t *testing.T) {
	e := newApprovalEnv(t, nil)
	a := e.ask(t, `{"source":"s","title":"t","allow":[{"label":"Yes"}]}`)
	// A short wait with no answer returns the approval still pending.
	start := time.Now()
	if got := decode[api.Approval](t, e.do(t, http.MethodGet, "/v1/approvals/"+a.Id+"?wait=1", writeTok, nil)); got.State != api.ApprovalStatePending {
		t.Fatalf("after wait: %+v", got)
	}
	if time.Since(start) < 900*time.Millisecond {
		t.Fatal("wait=1 returned at once")
	}
	done := make(chan api.Approval, 1)
	go func() {
		done <- decode[api.Approval](t, e.do(t, http.MethodGet, "/v1/approvals/"+a.Id+"?wait=30", writeTok, nil))
	}()
	time.Sleep(100 * time.Millisecond)
	start = time.Now()
	if rec := e.answer(t, a.Id, appTok, `{"choice":"allow"}`); rec.Code != http.StatusOK {
		t.Fatalf("answer: %d", rec.Code)
	}
	select {
	case got := <-done:
		if got.State != api.ApprovalStateAnswered || got.Answer.Outcome != api.ApprovalAnswerOutcomeAllow {
			t.Fatalf("woken with %+v", got)
		}
		if time.Since(start) > 5*time.Second {
			t.Fatal("the wait did not wake on the answer")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the wait never returned")
	}
}

// The wait outlives the server's read and write timeouts, as heraldo-server
// sets them.
func TestApprovalWaitPastServerTimeouts(t *testing.T) {
	e := newApprovalEnv(t, nil)
	a := e.ask(t, `{"source":"s","title":"t","allow":[{"label":"Yes"}]}`)
	srv := httptest.NewUnstartedServer(e.h)
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = time.Second, time.Second
	srv.Start()
	defer srv.Close()
	go func() {
		time.Sleep(2 * time.Second)
		e.answer(t, a.Id, appTok, `{"choice":"allow"}`)
	}()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/approvals/"+a.Id+"?wait=4", nil)
	req.Header.Set("Authorization", "Bearer "+writeTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("wait cut off: %v", err)
	}
	defer resp.Body.Close()
	var got api.Approval
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %v", resp.StatusCode, err)
	}
	if got.State != api.ApprovalStateAnswered {
		t.Fatalf("state %s", got.State)
	}
}

func TestApprovalDedup(t *testing.T) {
	e := newApprovalEnv(t, nil)
	body := `{"source":"s","title":"t","allow":[{"label":"Yes"}],"dedup":"run-42"}`
	a := e.ask(t, body)
	rec := e.do(t, http.MethodPost, "/v1/approvals", writeTok, []byte(body))
	if rec.Code != http.StatusOK || decode[api.Approval](t, rec).Id != a.Id {
		t.Fatalf("repeat: %d %s", rec.Code, rec.Body)
	}
	// Another token's repeat learns nothing of the first approval.
	if rec := e.do(t, http.MethodPost, "/v1/approvals", appTok, []byte(body)); rec.Code != http.StatusConflict ||
		strings.Contains(rec.Body.String(), a.Id) {
		t.Fatalf("repeat by another token: %d %s", rec.Code, rec.Body)
	}
	e.post(t, `{"source":"s","kind":"message","dedup":"plain-1"}`)
	if rec := e.do(t, http.MethodPost, "/v1/approvals", writeTok,
		[]byte(`{"source":"s","title":"t","allow":[{"label":"Yes"}],"dedup":"plain-1"}`)); rec.Code != http.StatusConflict {
		t.Fatalf("dedup of a plain event: %d", rec.Code)
	}
}

func TestApprovalStandby(t *testing.T) {
	e := newApprovalEnv(t, func(o *Options) { o.Standby = true })
	if rec := e.do(t, http.MethodPost, "/v1/approvals", writeTok, []byte(`{"source":"s","title":"t","allow":[{"label":"x"}]}`)); rec.Code != http.StatusConflict {
		t.Fatalf("standby create: %d", rec.Code)
	}
	if rec := e.answer(t, "apr_x", appTok, `{"choice":"allow"}`); rec.Code != http.StatusConflict {
		t.Fatalf("standby answer: %d", rec.Code)
	}
}

func TestApprovalSkipsDeliverySettings(t *testing.T) {
	e := newApprovalEnv(t, nil)
	if rec := e.do(t, http.MethodPut, "/v1/settings/delivery.enabled", adminTok, []byte(`{"value":true}`)); rec.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do(t, http.MethodPost, "/v1/delivery", adminTok, []byte(`{"match":{"source":"deploy"},"deliver":"drop"}`)); rec.Code != http.StatusCreated {
		t.Fatalf("row: %d %s", rec.Code, rec.Body)
	}
	a := e.ask(t, `{"source":"deploy","title":"t","allow":[{"label":"x"}]}`)
	var ev api.Event
	decodeInto(t, e.event(t, a.EventId), &ev)
	if ev.Deliver != nil {
		t.Fatalf("approval stamped %+v", ev.Deliver)
	}
}
