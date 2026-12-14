package mcptools

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestApprovalTools(t *testing.T) {
	f := newFixture(t)
	ro := f.connect(false)
	if _, ok := ro.tools["approval_request"]; ok {
		t.Fatal("approval_request listed without a write token")
	}
	s := f.connect(true)

	// wait_s 0 returns at once, pending.
	out, text := s.ok("approval_request", map[string]any{
		"title": "Run the migration?", "body": "Adds a column.",
		"allow": []map[string]any{{"id": "run", "label": "Run it"}}, "wait_s": 0, "dedup": "mig-1",
	})
	ap := out["approval"].(map[string]any)
	id := ap["id"].(string)
	if ap["state"] != "pending" || out["allowed"] != false || out["duplicate"] != false || !strings.Contains(text, "still pending") {
		t.Fatalf("pending: %v\n%s", out, text)
	}
	// A retry with the same dedup returns the same approval.
	out, _ = s.ok("approval_request", map[string]any{"title": "Run the migration?", "wait_s": 0, "dedup": "mig-1"})
	if out["approval"].(map[string]any)["id"] != id || out["duplicate"] != true {
		t.Fatalf("dedup: %v", out)
	}
	// The owner answers from the apps, with another write token.
	go func() {
		time.Sleep(200 * time.Millisecond)
		f.do(http.MethodPost, "/v1/approvals/"+id+"/answer", adminTok, `{"choice":"run","note":"ok"}`)
	}()
	out, text = ro.ok("approval_read", map[string]any{"id": id, "wait_s": 10})
	ans := out["approval"].(map[string]any)["answer"].(map[string]any)
	if out["allowed"] != true || ans["choice"] != "run" || ans["note"] != "ok" || !strings.Contains(text, `"Run it" (allow)`) {
		t.Fatalf("answered: %v\n%s", out, text)
	}

	// A deny is not allowed.
	out, _ = s.ok("approval_request", map[string]any{"title": "Drop it?", "wait_s": 0})
	id = out["approval"].(map[string]any)["id"].(string)
	f.do(http.MethodPost, "/v1/approvals/"+id+"/answer", adminTok, `{"choice":"deny"}`)
	if out, _ := ro.ok("approval_read", map[string]any{"id": id}); out["allowed"] != false ||
		out["approval"].(map[string]any)["answer"].(map[string]any)["outcome"] != "deny" {
		t.Fatalf("deny: %v", out)
	}
	if _, text, isErr := ro.call("approval_read", map[string]any{"id": "apr_nope"}); !isErr || !strings.Contains(text, "no approval apr_nope") {
		t.Fatalf("unknown id: %s", text)
	}
}
