package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/noahkiss/heraldo/api"
	"github.com/noahkiss/heraldo/internal/client"
	"github.com/noahkiss/heraldo/internal/version"
)

// approve's exit codes. 0 is allow and 2 is a usage error, as for every
// command.
const (
	approveDeny = 1
	// approveNoAnswer: the approval expired with no answer, or the wait
	// ran out while it was still pending.
	approveNoAnswer = 3
	// approveError: the server could not be asked or read.
	approveError = 4
)

// approve asks the owner a question and waits for the answer: heraldo
// approve [flags] <title>. It prints the choice's id and exits 0 on an
// allow choice and 1 on a deny choice.
func (a *app) approve(ctx context.Context, args []string) error {
	fs := a.flags("approve", "[flags] <title>")
	body := fs.String("body", "", "markdown shown with the question; - reads stdin")
	summary := fs.String("summary", "", "the one-line push text")
	var allow, deny listFlag
	fs.Var(&allow, "allow", "an allow choice, as Label or id=Label (repeatable, up to 4; default Allow)")
	fs.Var(&deny, "deny", "a deny choice, as Label or id=Label (repeatable, up to 2; default Deny)")
	timeout := fs.Duration("timeout", 0, "expire the approval after this long, such as 10m (30s to 168h)")
	onTimeout := fs.String("on-timeout", "", "the choice id that answers at expiry; default none")
	wait := fs.Duration("wait", 0, "stop waiting after this long; default until the answer, or the timeout")
	level := fs.String("level", "", "passive, active, time-sensitive (default) or critical")
	source := fs.String("source", "", "the sender (default $HERALDO_SOURCE, else heraldo-cli)")
	project := fs.String("project", "", "the project (default $HERALDO_PROJECT)")
	host := fs.String("host", "", "the machine the question is about")
	link := fs.String("url", "", "a link the event carries")
	dedup := fs.String("dedup", "", "an idempotency id: a retry with it waits on the first approval")
	asJSON := fs.Bool("json", false, "print the approval as JSON instead of the choice id")
	pos, err := parse(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		// 0 means allow here: help must not read as an answer.
		return &exitError{code: 2}
	}
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		fs.Usage()
		return errUsage
	}
	in := api.ApprovalInput{Title: pos[0]}
	if in.Allow, err = choices(allow, "Allow"); err != nil {
		fmt.Fprintf(a.stderr, "heraldo approve: --allow: %v\n", err)
		return errUsage
	}
	ds, err := choices(deny, "Deny")
	if err != nil {
		fmt.Fprintf(a.stderr, "heraldo approve: --deny: %v\n", err)
		return errUsage
	}
	in.Deny = &ds
	in.Source = first(*source, a.setting(envSource), "heraldo-cli")
	if *body == "-" {
		b, err := io.ReadAll(io.LimitReader(a.stdin, 256<<10+1))
		if err != nil {
			return &exitError{approveError, err}
		}
		*body = string(b)
	}
	for _, f := range []struct {
		v   string
		dst **string
	}{{*body, &in.Body}, {*summary, &in.Summary}, {first(*project, a.setting(envProject)), &in.Project},
		{*host, &in.Host}, {*link, &in.Url}, {*dedup, &in.Dedup}, {*onTimeout, &in.OnTimeout}} {
		if f.v != "" {
			v := f.v
			*f.dst = &v
		}
	}
	if *level != "" {
		l := api.Level(*level)
		in.Level = &l
	}
	if *timeout != 0 {
		n := int(timeout.Round(time.Second) / time.Second)
		in.TimeoutS = &n
	}
	c, err := a.approveClient()
	if err != nil {
		return &exitError{approveError, err}
	}
	ap, _, err := c.CreateApproval(ctx, in)
	if err != nil {
		if client.IsStatus(err, 400) {
			return &exitError{2, err}
		}
		return &exitError{approveError, err}
	}
	fmt.Fprintf(a.stderr, "heraldo approve: asked %s; waiting for the answer\n", ap.Id)
	ap, err = a.waitApproval(ctx, c, ap, *wait)
	if err != nil {
		return &exitError{approveError, err}
	}
	if *asJSON {
		b, _ := json.Marshal(ap)
		fmt.Fprintln(a.stdout, string(b))
	}
	switch {
	case ap.Answer == nil && ap.State == api.ApprovalStatePending:
		fmt.Fprintf(a.stderr, "heraldo approve: no answer yet to %s\n", ap.Id)
		return &exitError{code: approveNoAnswer}
	case ap.Answer == nil:
		fmt.Fprintf(a.stderr, "heraldo approve: %s expired with no answer\n", ap.Id)
		return &exitError{code: approveNoAnswer}
	}
	if !*asJSON {
		fmt.Fprintln(a.stdout, ap.Answer.Choice)
	}
	how := "answered"
	if ap.State == api.ApprovalStateExpired {
		how = "timed out to"
	}
	fmt.Fprintf(a.stderr, "heraldo approve: %s %q (%s)\n", how, ap.Answer.Label, ap.Answer.Outcome)
	if ap.Answer.Note != nil {
		fmt.Fprintf(a.stderr, "note: %s\n", *ap.Answer.Note)
	}
	if ap.Answer.Outcome == api.ApprovalAnswerOutcomeDeny {
		return &exitError{code: approveDeny}
	}
	return nil
}

// waitApproval waits for the answer: for wait when set, else until the
// expiry when the approval has one (plus a margin for the sweep), else
// until ctx ends. A failed call is tried again after a pause, so a laptop
// that sleeps or a network that drops keeps waiting.
func (a *app) waitApproval(ctx context.Context, c *client.Client, ap api.Approval, wait time.Duration) (api.Approval, error) {
	var end time.Time
	switch {
	case wait > 0:
		end = time.Now().Add(wait)
	case ap.ExpiresAt != nil:
		end = ap.ExpiresAt.Add(30 * time.Second)
	}
	fails := 0
	for ap.State == api.ApprovalStatePending {
		step := client.MaxApprovalWait
		if !end.IsZero() {
			left := time.Until(end)
			if left <= 0 {
				return ap, nil
			}
			step = min(step, max(left, time.Second))
		}
		got, err := c.Approval(ctx, ap.Id, step)
		if err == nil {
			ap, fails = got, 0
			continue
		}
		if ctx.Err() != nil {
			return ap, ctx.Err()
		}
		var ce *client.Error
		if errors.As(err, &ce) && ce.Status < 500 {
			return ap, err
		}
		if fails++; fails > 30 {
			return ap, err
		}
		select {
		case <-ctx.Done():
			return ap, ctx.Err()
		case <-time.After(min(time.Duration(fails)*2*time.Second, 30*time.Second)):
		}
	}
	return ap, nil
}

// approveClient is the client for approve: the write token asks and reads.
// It needs no read token.
func (a *app) approveClient() (*client.Client, error) {
	u := a.setting(envURL)
	if u == "" {
		return nil, fmt.Errorf("%s is not set: the server root, such as https://heraldo.example.net", envURL)
	}
	w := a.setting(envWriteToken)
	if w == "" {
		return nil, fmt.Errorf("%s is not set: approve asks with a write token", envWriteToken)
	}
	return &client.Client{BaseURL: u, Token: first(a.setting(envToken), w), WriteToken: w, HTTP: a.http,
		UserAgent: "heraldo-cli/" + version.String()}, nil
}

// choices parses --allow or --deny values, Label or id=Label, into
// choices; none gives one choice labelled def.
func choices(vals []string, def string) ([]api.ApprovalChoice, error) {
	if len(vals) == 0 {
		return []api.ApprovalChoice{{Label: def}}, nil
	}
	out := make([]api.ApprovalChoice, 0, len(vals))
	for _, v := range vals {
		c := api.ApprovalChoice{Label: v}
		if id, label, ok := strings.Cut(v, "="); ok && id != "" && !strings.ContainsAny(id, " \t") {
			c.Id, c.Label = &id, label
		}
		if strings.TrimSpace(c.Label) == "" {
			return nil, fmt.Errorf("%q has no label", v)
		}
		out = append(out, c)
	}
	return out, nil
}

// first is the first value that is not empty.
func first(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}
