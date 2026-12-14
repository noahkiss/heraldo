package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/noahkiss/heraldo/internal/settings"
)

// The Forgejo Actions webhook intake. docs/api.md, "Forgejo webhooks".
//
//	POST /v1/hooks/forgejo
//
// Forgejo signs the raw body with the webhook secret (hex HMAC-SHA256 in
// X-Forgejo-Signature) and sends no bearer token, so the signature is the
// credential. The payload is Forgejo's ActionPayload (modules/structs):
// {action, run, prior_status}, where run is an ActionRun.

// forgejoSource is the source of every event the intake stores.
const forgejoSource = "forgejo"

// errStandbyHook is why a standby refuses a webhook.
const errStandbyHook = "this server is a standby; point the webhook at the primary"

// forgejoRun is the part of Forgejo's ActionRun the intake reads. Every field
// may be missing.
type forgejoRun struct {
	ID         int64  `json:"id"`
	Title      string `json:"title"`
	WorkflowID string `json:"workflow_id"`
	Index      int64  `json:"index_in_repo"`
	PrettyRef  string `json:"prettyref"`
	CommitSHA  string `json:"commit_sha"`
	Event      string `json:"event"`
	Status     string `json:"status"`
	HTMLURL    string `json:"html_url"`
	Repo       *struct {
		Name     string `json:"name"`
		FullName string `json:"full_name"`
		Owner    *struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repository"`
	TriggerUser *struct {
		Login string `json:"login"`
	} `json:"trigger_user"`
}

type forgejoPayload struct {
	Action      string      `json:"action"`
	PriorStatus string      `json:"prior_status"`
	Run         *forgejoRun `json:"run"`
}

func (s *server) forgejoHook(w http.ResponseWriter, r *http.Request) {
	if who, _ := r.Context().Value(ctxKey{}).(*string); who != nil {
		*who = "forgejo-hook"
	}
	secret := settings.From[string](s.Settings, "hooks.forgejo_secret")
	if secret == "" {
		writeError(w, http.StatusNotFound, "the Forgejo webhook is off: set hooks.forgejo_secret")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxRequestBytes))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body over %d bytes", MaxRequestBytes)
			return
		}
		writeError(w, http.StatusBadRequest, "read body: %v", err)
		return
	}
	if !forgejoSigned(raw, secret, r.Header.Get("X-Forgejo-Signature")) {
		writeError(w, http.StatusUnauthorized, "missing or wrong X-Forgejo-Signature")
		return
	}
	if s.Standby {
		writeError(w, http.StatusConflict, errStandbyHook)
		return
	}
	var p forgejoPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		writeError(w, http.StatusBadRequest, "body: %v", err)
		return
	}
	event := r.Header.Get("X-Forgejo-Event")
	if event == "" && p.Action != "" {
		event = "action_run_" + p.Action
	}
	var open bool
	switch event {
	case "action_run_failure":
		open = true
	case "action_run_recover", "action_run_success":
	default:
		w.WriteHeader(http.StatusNoContent)
		return
	}
	run := p.Run
	if run == nil {
		writeError(w, http.StatusBadRequest, "body: no run")
		return
	}
	// Forgejo sends action_run_failure for every finished run that did not
	// succeed. A run someone cancelled, or one that was skipped, is no failure.
	if open && (run.Status == "cancelled" || run.Status == "skipped") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	full, name := forgejoRepo(run)
	if full == "" || run.WorkflowID == "" {
		writeError(w, http.StatusBadRequest, "body: the run names no repository or workflow_id")
		return
	}
	key := forgejoKey(full, run.WorkflowID)
	if !open {
		// Only a run that follows a failure resolves; a success with no open
		// incident stores nothing. A redelivered resolve stores nothing too.
		state, err := s.Store.IncidentState(r.Context(), key)
		if err != nil {
			s.Logger.Error("forgejo hook: incident state", "err", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if state != "open" && state != "acked" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	in, err := s.Validator.Fields(forgejoEvent(p, event, r.Header.Get("X-Forgejo-Delivery"), raw, full, name, key, open))
	if err != nil {
		s.badInput(w, err)
		return
	}
	s.store(w, r, in)
}

// forgejoSigned reports whether sig is the hex HMAC-SHA256 of raw under
// secret. It compares in constant time.
func forgejoSigned(raw []byte, secret, sig string) bool {
	got, err := hex.DecodeString(strings.TrimSpace(sig))
	if err != nil || len(got) != sha256.Size {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(raw)
	return hmac.Equal(got, m.Sum(nil))
}

// forgejoRepo returns the run's repository as owner/name, and its name.
func forgejoRepo(run *forgejoRun) (full, name string) {
	if run.Repo == nil {
		return "", ""
	}
	full, name = run.Repo.FullName, run.Repo.Name
	if full == "" && name != "" && run.Repo.Owner != nil && run.Repo.Owner.Login != "" {
		full = run.Repo.Owner.Login + "/" + name
	}
	if name == "" {
		name = full[strings.LastIndex(full, "/")+1:]
	}
	return full, name
}

// forgejoKey is the incident key of a repository's workflow:
// ci:<owner>/<repo>:<workflow_id>. The key holds at most 255 characters.
func forgejoKey(full, workflow string) string {
	return cut("ci:"+full+":"+workflow, 255)
}

// forgejoEvent is the envelope for a failure (open) or a recovery.
func forgejoEvent(p forgejoPayload, event, delivery string, raw []byte, full, name, key string, open bool) map[string]any {
	run := p.Run
	workflow := strings.TrimSuffix(strings.TrimSuffix(run.WorkflowID, ".yml"), ".yaml")
	sum := sha256.Sum256(raw)
	f := map[string]any{
		"source": forgejoSource, "kind": "incident", "key": key,
		// The body's hash, not the delivery id: Forgejo gives a redelivery
		// from its UI a new delivery id, and the same body.
		"dedup": "forgejo:" + hex.EncodeToString(sum[:16]),
	}
	if open {
		f["action"], f["level"] = "open", "active"
		f["title"] = cut(fmt.Sprintf("%s: %s failed", name, workflow), 256)
	} else {
		f["action"], f["level"] = "resolve", "passive"
		f["title"] = cut(fmt.Sprintf("%s: %s passing again", name, workflow), 256)
	}
	var parts []string
	if run.PrettyRef != "" {
		parts = append(parts, run.PrettyRef)
	}
	if sha := run.CommitSHA; sha != "" {
		parts = append(parts, "at "+sha[:min(7, len(sha))])
	}
	if run.TriggerUser != nil && run.TriggerUser.Login != "" {
		parts = append(parts, "by "+run.TriggerUser.Login)
	}
	if run.Index > 0 {
		parts = append(parts, "run #"+strconv.FormatInt(run.Index, 10))
	}
	if len(parts) > 0 {
		f["summary"] = cut(strings.Join(parts, " "), 178)
	}
	if run.Title != "" {
		f["body"] = cut(run.Title, 4096)
	}
	if u, err := url.Parse(run.HTMLURL); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		f["url"] = run.HTMLURL
	}
	d := map[string]any{"event": event, "repo": full, "workflow": run.WorkflowID}
	for k, v := range map[string]string{
		"delivery": delivery, "ref": run.PrettyRef, "commit": run.CommitSHA, "status": run.Status,
		"prior_status": p.PriorStatus, "trigger": run.Event, "title": run.Title, "url": run.HTMLURL,
	} {
		if v != "" {
			d[k] = v
		}
	}
	if run.ID > 0 {
		d["run_id"] = json.Number(strconv.FormatInt(run.ID, 10))
	}
	if run.Index > 0 {
		d["run_number"] = json.Number(strconv.FormatInt(run.Index, 10))
	}
	if run.TriggerUser != nil && run.TriggerUser.Login != "" {
		d["trigger_user"] = run.TriggerUser.Login
	}
	f["details"] = map[string]any{"forgejo": d}
	return f
}
