package mcp

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/open-mcp-ai/termcp/internal/approval"
	"github.com/open-mcp-ai/termcp/internal/urlticket"
)

// testTicketSigner is the test constructor: the key is random by design, and
// every property under test holds for any key.
func testTicketSigner(t *testing.T) *urlticket.Signer {
	t.Helper()
	s, err := urlticket.NewSigner()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestTransferURLsCarryATicketScopedToTheirRequest pins the A/B/C file path:
// file_urls and file_stat hand out URLs an agent without the deployment token
// can actually use, and what they hand out is not a general credential. The
// ticket must verify for the operation, session and path it was issued for, and
// for nothing else.
func TestTransferURLsCarryATicketScopedToTheirRequest(t *testing.T) {
	s, sid, _, _, _ := locatorFixture(t)
	signer := testTicketSigner(t)
	s.SetURLTickets(signer)
	path := filepath.Join(t.TempDir(), "probe.txt")

	res, err := s.handleGetFileURLs(context.Background(),
		makeRequest(map[string]any{"session_id": sid, "remote_path": path}))
	if err != nil || res.IsError {
		t.Fatalf("file_urls failed: %v %v", err, res)
	}
	body := parseResult(t, res)
	for _, op := range []string{urlticket.OpUpload, urlticket.OpDownload} {
		raw, _ := body[op+"_url"].(string)
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("%s_url = %q is not a URL: %v", op, raw, err)
		}
		tok := u.Query().Get("ticket")
		if tok == "" {
			t.Fatalf("%s_url carries no ticket: %s", op, raw)
		}
		if got := u.Query().Get("path"); got != path {
			t.Errorf("%s_url path = %q, want %q", op, got, path)
		}
		if !signer.Verify(tok, op, sid, path) {
			t.Errorf("the %s ticket does not verify for the session and path the URL names", op)
		}
		// The same token must not authorize the other operation or another path.
		otherOp := urlticket.OpDownload
		if op == urlticket.OpDownload {
			otherOp = urlticket.OpUpload
		}
		if signer.Verify(tok, otherOp, sid, path) {
			t.Errorf("the %s ticket also verifies as a %s", op, otherOp)
		}
		if signer.Verify(tok, op, sid, path+".other") {
			t.Errorf("the %s ticket also verifies for another path", op)
		}
	}

	// file_stat is the other tool that hands URLs out; it must build them through
	// the same path, or the two doors disagree about whether a caller can transfer.
	if err := os.WriteFile(path, []byte("probe"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = s.handleFileStat(context.Background(),
		makeRequest(map[string]any{"session_id": sid, "remote_path": path}))
	if err != nil || res.IsError {
		t.Fatalf("file_stat failed: %v %v", err, res)
	}
	stat := parseResult(t, res)
	for _, op := range []string{urlticket.OpUpload, urlticket.OpDownload} {
		raw, _ := stat[op+"_url"].(string)
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("file_stat %s_url = %q is not a URL: %v", op, raw, err)
		}
		if got := u.Query().Get("ticket"); got == "" || !signer.Verify(got, op, sid, path) {
			t.Errorf("file_stat %s_url does not carry a usable ticket: %s", op, raw)
		}
	}
}

// TestAnUploadTicketIsWithheldWhileReviewHoldsFileWrites pins the security half
// of the feature: the REST upload route is the operator's surface and is not
// reviewed, so handing the agent a ticket to it while the session holds file
// writes would be an approval bypass. Downloads are not gated by review, so
// their ticket stays.
func TestAnUploadTicketIsWithheldWhileReviewHoldsFileWrites(t *testing.T) {
	s, sid, _, _, _ := locatorFixture(t)
	signer := testTicketSigner(t)
	s.SetURLTickets(signer)
	sess, bad := s.requireSession(sid)
	if bad != nil {
		t.Fatalf("the fixture session is missing: %v", bad)
	}
	t.Cleanup(sess.DisableApproval)
	if err := sess.EnableApprovalScoped(1, time.Minute, []approval.Kind{approval.KindFileWrite}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "probe.txt")
	ticketFor := func(op string) string {
		t.Helper()
		res, err := s.handleGetFileURLs(context.Background(),
			makeRequest(map[string]any{"session_id": sid, "remote_path": path}))
		if err != nil || res.IsError {
			t.Fatalf("file_urls failed: %v %v", err, res)
		}
		raw, _ := parseResult(t, res)[op+"_url"].(string)
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("%s_url = %q is not a URL: %v", op, raw, err)
		}
		return u.Query().Get("ticket")
	}

	if got := ticketFor(urlticket.OpUpload); got != "" {
		t.Error("an upload ticket was issued while review holds file writes")
	}
	if got := ticketFor(urlticket.OpDownload); got == "" {
		t.Error("the download ticket was withheld, but review does not gate reads")
	}

	// A scope that does not hold file writes leaves the upload ticket alone: the
	// question is what THIS session reviews, not whether review is on at all.
	if err := sess.EnableApprovalScoped(1, time.Minute, []approval.Kind{approval.KindShellInput}); err != nil {
		t.Fatal(err)
	}
	if got := ticketFor(urlticket.OpUpload); got == "" {
		t.Error("review of shell input withheld the upload ticket")
	}
}

// TestDataThatLooksLikeAShellCallSaysItWasLiteral pins the warning half of the
// `$(...)` trap. The write is still literal — that is the design — but a caller
// that meant "send this file" sees a sentence naming the mistake instead of a
// bare 200 that reads as success.
func TestDataThatLooksLikeAShellCallSaysItWasLiteral(t *testing.T) {
	s, sid, _, _, _ := locatorFixture(t)
	p := filepath.Join(t.TempDir(), "literal.txt")
	const data = "$(cat /tmp/whatever)"
	res, err := s.handleFileWrite(context.Background(),
		makeRequest(map[string]any{"session_id": sid, "remote_path": p, "data": data}))
	if err != nil || res.IsError {
		t.Fatalf("file_write failed: %v %v", err, res)
	}
	body := parseResult(t, res)
	warning, _ := body["warning"].(string)
	if warning == "" {
		t.Fatalf("a shell-substitution-looking --data answered without a warning: %v", body)
	}
	if !strings.Contains(warning, "$(") || !strings.Contains(warning, "upload_url") {
		t.Errorf("the warning does not name both the literal read and the working route: %q", warning)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != data {
		t.Errorf("the bytes changed: got %q, %v; want the literal %q", b, err, data)
	}

	// A value that does not look like a substitution is still silent, so scripts
	// and ordinary text do not carry noise.
	res, err = s.handleFileWrite(context.Background(),
		makeRequest(map[string]any{"session_id": sid, "remote_path": p, "data": "plain text"}))
	if err != nil || res.IsError {
		t.Fatalf("file_write failed: %v %v", err, res)
	}
	if _, ok := parseResult(t, res)["warning"]; ok {
		t.Error("plain data answered with a warning")
	}
}

// TestTheWriteReplyRendersTheLiteralDataWarning covers the directive path too:
// the handler field is only useful if the `term` envelope renders it, and the
// caller that made the mistake reads that envelope, not the JSON handler result.
func TestTheWriteReplyRendersTheLiteralDataWarning(t *testing.T) {
	s := newTestServer(t)
	h := openPty(t, s)
	defer termText(t, s, map[string]any{"cmd": "close " + h})
	sid := strings.SplitN(h, ":", 2)[0]
	p := filepath.Join(t.TempDir(), "literal.txt")

	got := termText(t, s, map[string]any{
		"cmd": "write " + sid + " file " + p + " --data $(cat /tmp/x)",
	})
	if !strings.HasPrefix(got, "TERM/1 200") {
		t.Fatalf("the write was not a 200:\n%s", got)
	}
	if !strings.Contains(got, "warning:") || !strings.Contains(got, "upload_url") {
		t.Fatalf("the reply does not render the literal-data warning:\n%s", got)
	}
}
