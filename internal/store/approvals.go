package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/noahkiss/heraldo/api"
)

// ApprovalKeyPrefix starts the key of an approval's events:
// approval:<approval id>. The asking event and the outcome share it, so the
// outcome replaces the asking notification.
const ApprovalKeyPrefix = "approval:"

var (
	// ErrApprovalClosed is an answer to an approval already answered or
	// expired.
	ErrApprovalClosed = errors.New("the approval is no longer pending")
	// ErrUnknownChoice is an answer that names no choice of the approval.
	ErrUnknownChoice = errors.New("no choice of the approval has that id")
)

// ApprovalSpec is the question an approval asks, as the approvals row
// keeps it.
type ApprovalSpec struct {
	Title   string               `json:"title"`
	Source  string               `json:"source"`
	Project string               `json:"project,omitempty"`
	Allow   []api.ApprovalChoice `json:"allow"`
	Deny    []api.ApprovalChoice `json:"deny"`
}

// NewApproval is an approval stored with its asking event (NewEvent.Approval),
// in the same transaction.
type NewApproval struct {
	ID        string
	CreatedAt time.Time
	// CreatedBy is the name of the token that asked.
	CreatedBy string
	// ExpiresAt is zero for an approval that never expires.
	ExpiresAt time.Time
	// OnTimeout is the choice that answers at expiry; empty for none.
	OnTimeout string
	Spec      ApprovalSpec
}

// Snapshot is the approval as its asking event stores it: pending, with
// the event's id.
func (a *NewApproval) Snapshot(eventID string) api.Approval {
	out := api.Approval{
		Id: a.ID, EventId: eventID, State: api.ApprovalStatePending, Title: a.Spec.Title, Source: a.Spec.Source,
		Allow: a.Spec.Allow, Deny: a.Spec.Deny, CreatedAt: a.CreatedAt.UTC(),
	}
	if a.Spec.Project != "" {
		out.Project = &a.Spec.Project
	}
	if !a.ExpiresAt.IsZero() {
		t := a.ExpiresAt.UTC()
		out.ExpiresAt = &t
	}
	if a.OnTimeout != "" {
		out.OnTimeout = &a.OnTimeout
	}
	return out
}

func insertApproval(ctx context.Context, tx *sql.Tx, eventID string, a *NewApproval) error {
	spec, err := json.Marshal(a.Spec)
	if err != nil {
		return err
	}
	var onTimeout any
	if a.OnTimeout != "" {
		onTimeout = a.OnTimeout
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO approvals (id, event_id, created_at, created_by, expires_at, on_timeout, spec)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.ID, eventID, fmtTime(a.CreatedAt), a.CreatedBy, fmtTime(a.ExpiresAt), onTimeout, string(spec))
	return err
}

const approvalCols = `id, event_id, created_at, created_by, expires_at, on_timeout, spec, state,
	choice, note, answered_at, answered_by, outcome_event_id`

// approvalRow scans one row of approvalCols. It returns the approval and
// the name of the token that asked.
func approvalRow(sc interface{ Scan(...any) error }) (api.Approval, string, error) {
	var (
		a                                                        api.Approval
		created, createdBy, spec, state                          string
		expires, onTimeout, choice, note, at, by, outcomeEventID sql.NullString
	)
	if err := sc.Scan(&a.Id, &a.EventId, &created, &createdBy, &expires, &onTimeout, &spec, &state,
		&choice, &note, &at, &by, &outcomeEventID); err != nil {
		return api.Approval{}, "", err
	}
	var sp ApprovalSpec
	if err := json.Unmarshal([]byte(spec), &sp); err != nil {
		return api.Approval{}, "", err
	}
	a.State = api.ApprovalState(state)
	a.Title, a.Source, a.Allow, a.Deny = sp.Title, sp.Source, sp.Allow, sp.Deny
	if sp.Project != "" {
		a.Project = &sp.Project
	}
	a.CreatedAt = parseTime(created)
	if expires.Valid {
		t := parseTime(expires.String)
		a.ExpiresAt = &t
	}
	if onTimeout.Valid {
		a.OnTimeout = &onTimeout.String
	}
	if outcomeEventID.Valid {
		a.OutcomeEventId = &outcomeEventID.String
	}
	if choice.Valid {
		label, outcome, _ := sp.choice(choice.String)
		ans := api.ApprovalAnswer{Choice: choice.String, Label: label, Outcome: outcome,
			At: parseTime(at.String), By: by.String}
		if note.Valid && note.String != "" {
			ans.Note = &note.String
		}
		a.Answer = &ans
	}
	return a, createdBy, nil
}

// choice returns the label and side of the choice with id.
func (sp ApprovalSpec) choice(id string) (string, api.ApprovalAnswerOutcome, bool) {
	for _, c := range sp.Allow {
		if c.Id != nil && *c.Id == id {
			return c.Label, api.ApprovalAnswerOutcomeAllow, true
		}
	}
	for _, c := range sp.Deny {
		if c.Id != nil && *c.Id == id {
			return c.Label, api.ApprovalAnswerOutcomeDeny, true
		}
	}
	return "", "", false
}

// Approval returns one approval and the name of the token that asked.
func (s *Store) Approval(ctx context.Context, id string) (api.Approval, string, error) {
	a, by, err := approvalRow(s.db.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM approvals WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return api.Approval{}, "", ErrNotFound
	}
	return a, by, err
}

// ApprovalOfEvent returns the approval the event asked.
func (s *Store) ApprovalOfEvent(ctx context.Context, eventID string) (api.Approval, error) {
	a, _, err := approvalRow(s.db.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM approvals WHERE event_id = ?`, eventID))
	if errors.Is(err, sql.ErrNoRows) {
		return api.Approval{}, ErrNotFound
	}
	return a, err
}

// Approvals lists approvals newest first, in state when state is set.
func (s *Store) Approvals(ctx context.Context, state string, limit int) ([]api.Approval, error) {
	q := `SELECT ` + approvalCols + ` FROM approvals`
	var args []any
	if state != "" {
		q += ` WHERE state = ?`
		args = append(args, state)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.Approval{}
	for rows.Next() {
		a, _, err := approvalRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AnswerApproval records the first answer to a pending approval. An
// approval already answered, or past its expiry, gives ErrApprovalClosed;
// a choice it does not offer gives ErrUnknownChoice.
func (s *Store) AnswerApproval(ctx context.Context, id, choice, note, by string, now time.Time) (api.Approval, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	a, _, err := s.Approval(ctx, id)
	if err != nil {
		return api.Approval{}, err
	}
	if a.State != api.ApprovalStatePending || (a.ExpiresAt != nil && !now.Before(*a.ExpiresAt)) {
		return a, ErrApprovalClosed
	}
	sp := ApprovalSpec{Allow: a.Allow, Deny: a.Deny}
	if _, _, ok := sp.choice(choice); !ok {
		return a, ErrUnknownChoice
	}
	var n any
	if note != "" {
		n = note
	}
	res, err := s.db.ExecContext(ctx, `UPDATE approvals SET state = 'answered', choice = ?, note = ?,
		answered_at = ?, answered_by = ? WHERE id = ? AND state = 'pending'`,
		choice, n, fmtTime(now), by, id)
	if err != nil {
		return api.Approval{}, err
	}
	if k, _ := res.RowsAffected(); k != 1 {
		return a, ErrApprovalClosed
	}
	s.changed(DomainApprovals)
	a, _, err = s.Approval(ctx, id)
	return a, err
}

// ExpireApprovals closes every pending approval whose expiry is at or
// before now, with its on_timeout choice as the answer when it has one. It
// returns the approvals it closed.
func (s *Store) ExpireApprovals(ctx context.Context, now time.Time) ([]api.Approval, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM approvals WHERE state = 'pending' AND expires_at <= ?`, fmtTime(now))
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []api.Approval
	for _, id := range ids {
		res, err := s.db.ExecContext(ctx, `UPDATE approvals SET state = 'expired',
			choice = on_timeout, answered_at = CASE WHEN on_timeout IS NULL THEN NULL ELSE ? END,
			answered_by = CASE WHEN on_timeout IS NULL THEN NULL ELSE 'timeout' END
			WHERE id = ? AND state = 'pending'`, fmtTime(now), id)
		if err != nil {
			return out, err
		}
		if k, _ := res.RowsAffected(); k != 1 {
			continue
		}
		a, _, err := s.Approval(ctx, id)
		if err != nil {
			return out, err
		}
		out = append(out, a)
	}
	if len(out) > 0 {
		s.changed(DomainApprovals)
	}
	return out, nil
}

// SetApprovalOutcome records the event that stored the approval's answer
// or expiry.
func (s *Store) SetApprovalOutcome(ctx context.Context, id, eventID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE approvals SET outcome_event_id = ? WHERE id = ?`, eventID, id)
	return s.bumpIf(err, DomainApprovals)
}

// WithApprovals sets approval, as it stands now, on each record that asked
// an approval or recorded its outcome. The stored event keeps the approval
// as it was asked; a read always shows the live state.
func (s *Store) WithApprovals(ctx context.Context, recs []Record) error {
	if len(recs) == 0 {
		return nil
	}
	ids := make([]any, 0, len(recs))
	for _, r := range recs {
		ids = append(ids, r.ID)
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := s.db.QueryContext(ctx, `SELECT `+approvalCols+` FROM approvals
		WHERE event_id IN (`+marks+`) OR outcome_event_id IN (`+marks+`)`, append(ids, ids...)...)
	if err != nil {
		return err
	}
	by := map[string]api.Approval{}
	for rows.Next() {
		a, _, err := approvalRow(rows)
		if err != nil {
			rows.Close()
			return err
		}
		by[a.EventId] = a
		if a.OutcomeEventId != nil {
			by[*a.OutcomeEventId] = a
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for i, r := range recs {
		a, ok := by[r.ID]
		if !ok {
			continue
		}
		raw, err := replaceField(r.Event, "approval", a)
		if err != nil {
			return err
		}
		recs[i].Event = raw
	}
	return nil
}

// replaceField sets name on the JSON object obj, replacing a value it
// already has.
func replaceField(obj json.RawMessage, name string, v any) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(obj, &m); err != nil {
		return nil, err
	}
	if _, ok := m[name]; !ok {
		return withField(obj, name, v)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	m[name] = b
	return json.Marshal(m)
}
