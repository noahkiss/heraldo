package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/noahkiss/heraldo/api"
)

// MaxApprovalWait is the longest one GET /v1/approvals/{id}?wait= holds.
// WaitApproval loops for longer waits.
const MaxApprovalWait = 120 * time.Second

// ErrNoApprovals means the server has no approvals API: it is older.
var ErrNoApprovals = errors.New("the server has no approvals; it needs a newer heraldo-server")

func noApprovals(err error) error {
	if IsStatus(err, http.StatusMethodNotAllowed) {
		return ErrNoApprovals
	}
	return err
}

// CreateApproval asks the owner a question, with the write token. created
// is false when the server answered a repeated dedup with the first
// approval.
func (c *Client) CreateApproval(ctx context.Context, in api.ApprovalInput) (api.Approval, bool, error) {
	var a api.Approval
	req, err := c.request(ctx, http.MethodPost, "/v1/approvals", nil, c.writeToken(), in)
	if err != nil {
		return a, false, err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return a, false, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return a, false, err
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		// An older server has no such path.
		return a, false, ErrNoApprovals
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return a, false, errorFrom(resp.StatusCode, raw)
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return a, false, fmt.Errorf("decode POST /v1/approvals: %w", err)
	}
	return a, resp.StatusCode == http.StatusCreated, nil
}

// Approval returns one approval, with the read token, which reads any. A
// client whose Token is a write token reads only the approvals it asked.
// wait > 0 holds the call until the approval is no longer pending,
// for at most wait (capped at MaxApprovalWait).
func (c *Client) Approval(ctx context.Context, id string, wait time.Duration) (api.Approval, error) {
	var a api.Approval
	q := url.Values{}
	cc := c
	if wait > 0 {
		wait = min(wait, MaxApprovalWait)
		q.Set("wait", strconv.Itoa(int(wait/time.Second)))
		if c.HTTP == nil {
			x := *c
			x.HTTP = &http.Client{Timeout: wait + 15*time.Second}
			cc = &x
		}
	}
	err := cc.do(ctx, http.MethodGet, "/v1/approvals/"+url.PathEscape(id), q, c.Token, nil, &a)
	return a, noApprovals(err)
}

// WaitApproval waits until the approval is no longer pending, or for wait,
// in calls of at most MaxApprovalWait each, so a laptop that slept or a
// proxy that cut a call off costs one round. It returns the approval as it
// stands then.
func (c *Client) WaitApproval(ctx context.Context, id string, wait time.Duration) (api.Approval, error) {
	end := time.Now().Add(wait)
	for {
		left := time.Until(end)
		step := min(max(left, 0), MaxApprovalWait)
		if step > 0 && step < time.Second {
			step = time.Second
		}
		a, err := c.Approval(ctx, id, step)
		if err != nil || a.State != api.ApprovalStatePending || time.Until(end) <= 0 {
			return a, err
		}
	}
}

// Approvals lists approvals, newest first, with the read token; state
// keeps one state when set.
func (c *Client) Approvals(ctx context.Context, state string, limit int) ([]api.Approval, error) {
	q := url.Values{}
	if state != "" {
		q.Set("state", state)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var l api.ApprovalList
	err := c.do(ctx, http.MethodGet, "/v1/approvals", q, c.Token, nil, &l)
	return l.Approvals, noApprovals(err)
}
