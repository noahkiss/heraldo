package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/noahkiss/heraldo/api"
	"github.com/noahkiss/heraldo/internal/settings"
)

const hookSecret = "forgejo-hook-secret-for-tests"

// forgejoBody is an ActionPayload in the shape Forgejo sends, written by hand.
func forgejoBody(action, status string, runID int) []byte {
	return []byte(fmt.Sprintf(`{
  "action": %q,
  "run": {
    "id": %d,
    "title": "Fix the widget count",
    "repository": {"id": 7, "name": "widgets", "full_name": "acme/widgets", "owner": {"login": "acme"}},
    "workflow_id": "ci.yml",
    "index_in_repo": %d,
    "trigger_user": {"id": 3, "login": "alice"},
    "prettyref": "main",
    "commit_sha": "0123456789abcdef0123456789abcdef01234567",
    "event": "push",
    "event_payload": "{}",
    "status": %q,
    "html_url": "https://forgejo.example.com/acme/widgets/actions/runs/%d"
  },
  "prior_status": "running"
}`, action, runID, runID, status, runID))
}

func forgejoSign(body []byte, secret string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// hookEnv is a server with hooks.forgejo_secret set, or unset for "".
func hookEnv(t *testing.T, secret string, standby bool) *env {
	t.Helper()
	e := newEnvWith(t, func(o *Options) { o.Standby = standby })
	e.withSettings(t, settings.Options{Getenv: func(k string) string {
		if k == "HERALDO_HOOKS_FORGEJO_SECRET" {
			return secret
		}
		return ""
	}})
	return e
}

func (e *env) hook(t *testing.T, event, sig, delivery string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/hooks/forgejo", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	if event != "" {
		req.Header.Set("X-Forgejo-Event", event)
	}
	if sig != "" {
		req.Header.Set("X-Forgejo-Signature", sig)
	}
	if delivery != "" {
		req.Header.Set("X-Forgejo-Delivery", delivery)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// send posts body as event with a good signature.
func (e *env) sendHook(t *testing.T, event string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	return e.hook(t, event, forgejoSign(body, hookSecret), "d-"+event, body)
}

const hookKey = "ci:acme/widgets:ci.yml"

func (e *env) incidentState(t *testing.T) string {
	t.Helper()
	st, err := e.st.IncidentState(t.Context(), hookKey)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestForgejoHookFailureThenSuccess(t *testing.T) {
	e := hookEnv(t, hookSecret, false)
	rec := e.sendHook(t, "action_run_failure", forgejoBody("failure", "failure", 41))
	if rec.Code != http.StatusCreated {
		t.Fatalf("failure: %d %s", rec.Code, rec.Body)
	}
	ev := decode[api.Event](t, rec)
	if ev.Kind != api.KindIncident || *ev.Key != hookKey || *ev.Action != "open" || ev.Source != "forgejo" ||
		*ev.Level != api.LevelActive || *ev.Title != "widgets: ci failed" {
		t.Fatalf("open: %s", rec.Body)
	}
	if *ev.Url != "https://forgejo.example.com/acme/widgets/actions/runs/41" ||
		*ev.Summary != "main at 0123456 by alice run #41" {
		t.Fatalf("url or summary: %s", rec.Body)
	}
	d := (*ev.Details)["forgejo"].(map[string]any)
	if d["repo"] != "acme/widgets" || d["workflow"] != "ci.yml" || d["delivery"] != "d-action_run_failure" ||
		d["commit"] != "0123456789abcdef0123456789abcdef01234567" || d["trigger_user"] != "alice" {
		t.Fatalf("details: %v", d)
	}
	checkStored(t, storedSchema(t), rec.Body.Bytes())
	if st := e.incidentState(t); st != "open" {
		t.Fatalf("state %q", st)
	}

	rec = e.sendHook(t, "action_run_success", forgejoBody("success", "success", 42))
	if rec.Code != http.StatusCreated {
		t.Fatalf("success: %d %s", rec.Code, rec.Body)
	}
	ev = decode[api.Event](t, rec)
	if *ev.Action != "resolve" || *ev.Level != api.LevelPassive || *ev.Title != "widgets: ci passing again" {
		t.Fatalf("resolve: %s", rec.Body)
	}
	if st := e.incidentState(t); st != "resolved" {
		t.Fatalf("state %q", st)
	}
	// Forgejo up to 16 may follow the success with a recover: nothing more.
	if rec := e.sendHook(t, "action_run_recover", forgejoBody("recover", "success", 42)); rec.Code != http.StatusNoContent {
		t.Fatalf("recover after resolve: %d %s", rec.Code, rec.Body)
	}
	if n, _ := e.st.Count(t.Context()); n != 2 {
		t.Fatalf("stored %d events, want 2", n)
	}
}

func TestForgejoHookRecoverResolves(t *testing.T) {
	e := hookEnv(t, hookSecret, false)
	e.sendHook(t, "action_run_failure", forgejoBody("failure", "failure", 41))
	rec := e.sendHook(t, "action_run_recover", forgejoBody("recover", "success", 42))
	if rec.Code != http.StatusCreated || e.incidentState(t) != "resolved" {
		t.Fatalf("recover: %d %s", rec.Code, rec.Body)
	}
}

func TestForgejoHookStoresNothing(t *testing.T) {
	e := hookEnv(t, hookSecret, false)
	for _, c := range []struct{ event, action, status string }{
		{"action_run_success", "success", "success"}, // no open incident
		{"action_run_recover", "recover", "success"},
		{"action_run_failure", "failure", "cancelled"},
		{"action_run_failure", "failure", "skipped"},
		{"push", "", ""},
		{"workflow_run_failure", "run_completed", "failure"},
	} {
		if rec := e.sendHook(t, c.event, forgejoBody(c.action, c.status, 9)); rec.Code != http.StatusNoContent {
			t.Fatalf("%s %s: %d %s", c.event, c.status, rec.Code, rec.Body)
		}
	}
	if n, _ := e.st.Count(t.Context()); n != 0 {
		t.Fatalf("stored %d events", n)
	}
}

func TestForgejoHookSignature(t *testing.T) {
	e := hookEnv(t, hookSecret, false)
	body := forgejoBody("failure", "failure", 41)
	for name, sig := range map[string]string{
		"missing":      "",
		"other secret": forgejoSign(body, "not-the-secret"),
		"not hex":      "zz",
		"other body":   forgejoSign([]byte(`{}`), hookSecret),
		"prefixed":     "sha256=" + forgejoSign(body, hookSecret),
	} {
		if rec := e.hook(t, "action_run_failure", sig, "d1", body); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// A bearer token is no substitute for the signature.
	if rec := e.do(t, http.MethodPost, "/v1/hooks/forgejo", adminTok, body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bearer: %d", rec.Code)
	}
	if n, _ := e.st.Count(t.Context()); n != 0 {
		t.Fatalf("stored %d events", n)
	}
}

func TestForgejoHookOffWithoutSecret(t *testing.T) {
	e := hookEnv(t, "", false)
	body := forgejoBody("failure", "failure", 41)
	if rec := e.hook(t, "action_run_failure", forgejoSign(body, ""), "d1", body); rec.Code != http.StatusNotFound {
		t.Fatalf("off: %d %s", rec.Code, rec.Body)
	}
}

func TestForgejoHookStandby(t *testing.T) {
	e := hookEnv(t, hookSecret, true)
	if rec := e.sendHook(t, "action_run_failure", forgejoBody("failure", "failure", 41)); rec.Code != http.StatusConflict {
		t.Fatalf("standby: %d %s", rec.Code, rec.Body)
	}
}

func TestForgejoHookRedelivery(t *testing.T) {
	e := hookEnv(t, hookSecret, false)
	body := forgejoBody("failure", "failure", 41)
	first := e.hook(t, "action_run_failure", forgejoSign(body, hookSecret), "d1", body)
	// A redelivery from Forgejo's UI has a new delivery id and the same body.
	again := e.hook(t, "action_run_failure", forgejoSign(body, hookSecret), "d2", body)
	if first.Code != http.StatusCreated || again.Code != http.StatusOK {
		t.Fatalf("codes %d %d", first.Code, again.Code)
	}
	if decode[api.Event](t, first).Id != decode[api.Event](t, again).Id {
		t.Fatal("the redelivery stored a second event")
	}
	if n, _ := e.st.Count(t.Context()); n != 1 {
		t.Fatalf("stored %d events", n)
	}
}

func TestForgejoHookBadPayload(t *testing.T) {
	e := hookEnv(t, hookSecret, false)
	for name, body := range map[string]string{
		"not json":    `{`,
		"no run":      `{"action":"failure"}`,
		"no repo":     `{"action":"failure","run":{"workflow_id":"ci.yml","status":"failure"}}`,
		"no workflow": `{"action":"failure","run":{"repository":{"full_name":"acme/widgets"},"status":"failure"}}`,
	} {
		b := []byte(body)
		if rec := e.sendHook(t, "action_run_failure", b); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestForgejoKey(t *testing.T) {
	if k := forgejoKey("acme/widgets", "release.yaml"); k != "ci:acme/widgets:release.yaml" {
		t.Fatalf("key %q", k)
	}
	// A repository with only name and owner still gets owner/name.
	run := &forgejoRun{WorkflowID: "ci.yml"}
	if err := json.Unmarshal([]byte(`{"repository":{"name":"widgets","owner":{"login":"acme"}}}`), run); err != nil {
		t.Fatal(err)
	}
	if full, name := forgejoRepo(run); full != "acme/widgets" || name != "widgets" {
		t.Fatalf("repo %q %q", full, name)
	}
}
