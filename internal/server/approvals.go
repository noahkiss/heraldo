package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/noahkiss/heraldo/api"
	"github.com/noahkiss/heraldo/internal/auth"
	"github.com/noahkiss/heraldo/internal/ids"
	"github.com/noahkiss/heraldo/internal/store"
)

// Approvals: a sender asks the owner a question with allow and deny
// choices; the owner answers from the apps; the sender reads the answer,
// waiting for it with GET /v1/approvals/{id}?wait=. docs/api.md,
// "Approvals".

const (
	// ApprovalsEvery is how often the server expires approvals past their
	// timeout.
	ApprovalsEvery = 15 * time.Second
	// MaxApprovalWait caps GET /v1/approvals/{id}?wait=.
	MaxApprovalWait = 120 * time.Second
	// approvalLevel is an approval's level when it sets none: a script is
	// blocked on the answer.
	approvalLevel = api.LevelTimeSensitive
	maxNote       = 1000
)

var choiceID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

const (
	errStandbyApproval = "this server is a standby: approvals live on the primary"
	errSelfAnswer      = "the token that asked may not answer: answer from the apps, which hold another write token"
)

func (s *server) approvalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/approvals", s.auth(auth.ScopeWrite, false, s.createApproval))
	mux.HandleFunc("GET /v1/approvals", s.auth(auth.ScopeRead, false, s.listApprovals))
	// Any scope: a write token reads the approvals it asked (approvalReader).
	mux.HandleFunc("GET /v1/approvals/{id}", s.auth("", false, s.getApproval))
	mux.HandleFunc("POST /v1/approvals/{id}/answer", s.auth(auth.ScopeWrite, false, s.answerApproval))
}

// decodeBody reads a JSON body into v, refusing unknown fields.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxRequestBytes))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body over %d bytes", MaxRequestBytes)
			return false
		}
		writeError(w, http.StatusBadRequest, "read body: %v", err)
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "body: %v", err)
		return false
	}
	return true
}

// approvalChoices checks one side's choices and fills the default ids:
// side for the first, then side-2, side-3. seen collects the ids of both
// sides.
func approvalChoices(side string, in []api.ApprovalChoice, max int, seen map[string]bool) ([]api.ApprovalChoice, error) {
	if len(in) < 1 || len(in) > max {
		return nil, fmt.Errorf("%s: want 1 to %d choices", side, max)
	}
	out := make([]api.ApprovalChoice, len(in))
	for i, c := range in {
		n := utf8.RuneCountInString(c.Label)
		if n < 1 || n > 40 {
			return nil, fmt.Errorf("%s[%d].label: want 1 to 40 characters", side, i)
		}
		id := side
		if i > 0 {
			id = side + "-" + strconv.Itoa(i+1)
		}
		if c.Id != nil {
			id = *c.Id
		}
		if !choiceID.MatchString(id) {
			return nil, fmt.Errorf("%s[%d].id: want 1 to 32 of a-z 0-9 _ -, starting with a letter or digit", side, i)
		}
		if seen[id] {
			return nil, fmt.Errorf("%s[%d].id: %q is taken by another choice", side, i, id)
		}
		seen[id] = true
		out[i] = api.ApprovalChoice{Id: &id, Label: c.Label}
	}
	return out, nil
}

// createApproval is POST /v1/approvals.
func (s *server) createApproval(w http.ResponseWriter, r *http.Request) {
	if s.Standby {
		writeError(w, http.StatusConflict, errStandbyApproval)
		return
	}
	var in api.ApprovalInput
	if !decodeBody(w, r, &in) {
		return
	}
	seen := map[string]bool{}
	allow, err := approvalChoices("allow", in.Allow, 4, seen)
	if err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	denyIn := []api.ApprovalChoice{{Label: "Deny"}}
	if in.Deny != nil {
		denyIn = *in.Deny
	}
	deny, err := approvalChoices("deny", denyIn, 2, seen)
	if err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	now := s.Now().UTC()
	a := &store.NewApproval{
		ID: "apr_" + ids.New(now), CreatedAt: now, CreatedBy: tokenFrom(r).Name,
		Spec: store.ApprovalSpec{Title: in.Title, Source: in.Source, Allow: allow, Deny: deny},
	}
	if in.TimeoutS != nil {
		if *in.TimeoutS < 30 || *in.TimeoutS > 7*24*3600 {
			writeError(w, http.StatusBadRequest, "timeout_s: want 30 to 604800")
			return
		}
		a.ExpiresAt = now.Add(time.Duration(*in.TimeoutS) * time.Second)
	}
	if in.OnTimeout != nil {
		if in.TimeoutS == nil {
			writeError(w, http.StatusBadRequest, "on_timeout: needs timeout_s")
			return
		}
		if !seen[*in.OnTimeout] {
			writeError(w, http.StatusBadRequest, "on_timeout: %q names no choice", *in.OnTimeout)
			return
		}
		a.OnTimeout = *in.OnTimeout
	}
	level := approvalLevel
	if in.Level != nil {
		level = *in.Level
	}
	// The event's own limits (title, summary, body, host, project, url,
	// dedup) are the envelope's: the validator checks them.
	fields := map[string]any{
		"source": in.Source, "kind": string(api.KindMessage), "key": store.ApprovalKeyPrefix + a.ID,
		"title": in.Title, "level": string(level),
	}
	for k, v := range map[string]*string{"summary": in.Summary, "body": in.Body, "host": in.Host,
		"project": in.Project, "url": in.Url, "dedup": in.Dedup} {
		if v != nil {
			fields[k] = *v
		}
	}
	vin, err := s.Validator.Fields(fields)
	if err != nil {
		s.badInput(w, err)
		return
	}
	rec, created, err := s.insertWith(r.Context(), vin, insertOpts{noDelivery: true, approval: a})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not store the approval")
		return
	}
	got, err := s.Store.ApprovalOfEvent(r.Context(), rec.ID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusConflict, "dedup: an event that is not an approval already has this dedup id")
		return
	}
	if err != nil {
		s.Logger.Error("approval: read", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
		// A repeated dedup returns the first approval only to the token
		// that asked it, as GET does.
		if _, by, err := s.Store.Approval(r.Context(), got.Id); err != nil || by != tokenFrom(r).Name {
			writeError(w, http.StatusConflict, "dedup: another sender's approval already has this dedup id")
			return
		}
	}
	writeJSON(w, status, got)
}

// listApprovals is GET /v1/approvals.
func (s *server) listApprovals(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := q.Get("state")
	if state != "" && !api.ApprovalState(state).Valid() {
		writeError(w, http.StatusBadRequest, "state: want pending, answered or expired")
		return
	}
	limit := 50
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			writeError(w, http.StatusBadRequest, "limit: want 1 to 200")
			return
		}
		limit = n
	}
	s.expireApprovals(r.Context())
	as, err := s.Store.Approvals(r.Context(), state, limit)
	if err != nil {
		s.Logger.Error("approvals: list", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, api.ApprovalList{Approvals: as})
}

// mayRead reports whether t may read an approval that the token named
// askedBy asked: a token that reads may read any, a write token only its
// own.
func mayRead(t auth.Token, askedBy string, granted bool) bool {
	if granted {
		if auth.GrantAllows(t, auth.ScopeRead) {
			return true
		}
	} else if t.Scope.Allows(auth.ScopeRead) {
		return true
	}
	return t.Name != "" && t.Name == askedBy
}

// getApproval is GET /v1/approvals/{id}[?wait=<seconds>].
func (s *server) getApproval(w http.ResponseWriter, r *http.Request) {
	var wait time.Duration
	if v := r.URL.Query().Get("wait"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || time.Duration(n)*time.Second > MaxApprovalWait {
			writeError(w, http.StatusBadRequest, "wait: want whole seconds, 0 to %d", int(MaxApprovalWait/time.Second))
			return
		}
		wait = time.Duration(n) * time.Second
	}
	id := r.PathValue("id")
	_, granted := auth.GrantFrom(r.Context())
	a, by, err := s.Store.Approval(r.Context(), id)
	if err == nil && !mayRead(tokenFrom(r), by, granted) {
		// A write token learns nothing of another sender's approvals.
		err = store.ErrNotFound
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no approval with that id")
		return
	}
	if err != nil {
		s.Logger.Error("approval: read", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if a.State == api.ApprovalStatePending && wait > 0 {
		a, err = s.waitApproval(w, r, id, wait)
		if err != nil {
			if r.Context().Err() == nil {
				s.Logger.Error("approval: wait", "err", err)
				writeError(w, http.StatusInternalServerError, "internal error")
			}
			return
		}
	} else if a.State == api.ApprovalStatePending && a.ExpiresAt != nil && !s.Now().Before(*a.ExpiresAt) {
		s.expireApprovals(r.Context())
		a, _, err = s.Store.Approval(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	writeJSON(w, http.StatusOK, a)
}

// waitApproval holds the request until the approval is no longer pending,
// wait passes, or the server stops; then it returns the approval as it
// stands. It wakes on every change the revisions announce, and at the
// approval's expiry, which it applies itself.
func (s *server) waitApproval(w http.ResponseWriter, r *http.Request, id string, wait time.Duration) (api.Approval, error) {
	// The server's write timeout would cut a long wait off.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(wait + 10*time.Second))
	c := s.hub.subscribe()
	defer s.hub.unsubscribe(c)
	until := time.NewTimer(wait)
	defer until.Stop()
	for {
		a, _, err := s.Store.Approval(r.Context(), id)
		if err != nil {
			return a, err
		}
		if a.State != api.ApprovalStatePending {
			return a, nil
		}
		var expiry *time.Timer
		var fire <-chan time.Time
		if a.ExpiresAt != nil {
			d := a.ExpiresAt.Sub(s.Now())
			if d <= 0 {
				s.expireApprovals(r.Context())
				continue
			}
			expiry = time.NewTimer(d)
			fire = expiry.C
		}
		select {
		case <-r.Context().Done():
			return a, r.Context().Err()
		case <-s.Done:
			return a, nil
		case <-until.C:
			return a, nil
		case <-c:
		case <-fire:
		}
		if expiry != nil {
			expiry.Stop()
		}
	}
}

// answerApproval is POST /v1/approvals/{id}/answer.
func (s *server) answerApproval(w http.ResponseWriter, r *http.Request) {
	if s.Standby {
		writeError(w, http.StatusConflict, errStandbyApproval)
		return
	}
	t := tokenFrom(r)
	if auth.SenderOnly(t) {
		writeError(w, http.StatusForbidden, "token %q is a sender's credential and may not answer approvals", t.Name)
		return
	}
	var in api.ApprovalAnswerInput
	if !decodeBody(w, r, &in) {
		return
	}
	note := ""
	if in.Note != nil {
		note = *in.Note
	}
	if utf8.RuneCountInString(note) > maxNote {
		writeError(w, http.StatusBadRequest, "note: want at most %d characters", maxNote)
		return
	}
	id := r.PathValue("id")
	_, by, err := s.Store.Approval(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no approval with that id")
		return
	}
	if err != nil {
		s.Logger.Error("approval: read", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if by != "" && by == t.Name {
		writeError(w, http.StatusForbidden, errSelfAnswer)
		return
	}
	a, err := s.Store.AnswerApproval(r.Context(), id, in.Choice, note, t.Name, s.Now().UTC())
	switch {
	case errors.Is(err, store.ErrUnknownChoice):
		writeError(w, http.StatusBadRequest, "choice: %q is not a choice of this approval", in.Choice)
		return
	case errors.Is(err, store.ErrApprovalClosed):
		if a.State == api.ApprovalStatePending {
			// Past its expiry before the sweep ran: close it now.
			s.expireApprovals(r.Context())
		}
		writeError(w, http.StatusConflict, "the approval is no longer pending")
		return
	case err != nil:
		s.Logger.Error("approval: answer", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.recordOutcome(r.Context(), a)
	if got, _, err := s.Store.Approval(r.Context(), id); err == nil {
		a = got
	}
	writeJSON(w, http.StatusOK, a)
}

// RunApprovals expires approvals past their timeout now and each interval
// until ctx ends, and stores any outcome event a failed write left out.
// Only a primary runs it.
func (srv *Server) RunApprovals(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		srv.s.expireApprovals(ctx)
		srv.s.retryOutcomes(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// expireApprovals closes the approvals past their expiry and stores each
// one's outcome event.
func (s *server) expireApprovals(ctx context.Context) {
	if s.Standby {
		return
	}
	as, err := s.Store.ExpireApprovals(ctx, s.Now().UTC())
	if err != nil && ctx.Err() == nil {
		s.Logger.Error("approvals: expire", "err", err)
	}
	for _, a := range as {
		s.recordOutcome(ctx, a)
	}
}

// retryOutcomes stores the outcome event of every closed approval that
// has none.
func (s *server) retryOutcomes(ctx context.Context) {
	as, err := s.Store.Approvals(ctx, "", 200)
	if err != nil {
		return
	}
	for _, a := range as {
		if a.State != api.ApprovalStatePending && a.OutcomeEventId == nil {
			s.recordOutcome(ctx, a)
		}
	}
}

// outcomeTitle is the title of an approval's outcome event, such as
// "Deploy: Deploy web-1?" or "Expired: Deploy web-1?".
func outcomeTitle(a api.Approval) string {
	lead := "Expired"
	if a.Answer != nil {
		lead = a.Answer.Label
		if a.State == api.ApprovalStateExpired {
			lead += " (timed out)"
		}
	}
	t := lead + ": " + a.Title
	if utf8.RuneCountInString(t) > 256 {
		r := []rune(t)
		t = string(r[:255]) + "…"
	}
	return t
}

// recordOutcome stores the passive event that records an approval's answer
// or expiry. It shares the asking event's key, so its push replaces the
// asking notification on every device. A dedup id keeps it to one.
func (s *server) recordOutcome(ctx context.Context, a api.Approval) {
	fields := map[string]any{
		"source": a.Source, "kind": string(api.KindMessage), "key": store.ApprovalKeyPrefix + a.Id,
		"level": string(api.LevelPassive), "title": outcomeTitle(a), "dedup": "approval-outcome:" + a.Id,
	}
	if a.Project != nil {
		fields["project"] = *a.Project
	}
	if a.Answer != nil && a.Answer.Note != nil {
		fields["body"] = *a.Answer.Note
	}
	in, err := s.Validator.Fields(fields)
	if err != nil {
		s.Logger.Error("approval: outcome event", "approval", a.Id, "err", err)
		return
	}
	rec, _, err := s.insertWith(ctx, in, insertOpts{noDelivery: true})
	if err != nil {
		return
	}
	if err := s.Store.SetApprovalOutcome(ctx, a.Id, rec.ID); err != nil {
		s.Logger.Error("approval: outcome", "approval", a.Id, "err", err)
	}
}
