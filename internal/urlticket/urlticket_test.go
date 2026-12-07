package urlticket

import (
	"strings"
	"testing"
	"time"
)

// mustSigner is the test constructor: the key is random by design, and every
// property under test holds for any key.
func mustSigner(t *testing.T) *Signer {
	t.Helper()
	s, err := NewSigner()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestATicketNamesOneOperationSessionAndPath pins the whole scope: the three
// values travel inside the signed payload and every one of them is compared on
// verification. A ticket that verified for a different session or path would be
// a file-write capability the caller could redirect after it was issued.
func TestATicketNamesOneOperationSessionAndPath(t *testing.T) {
	s := mustSigner(t)
	tok := s.Sign(OpUpload, "sid-1", "/tmp/report.csv", time.Minute)
	if tok == "" {
		t.Fatal("Sign returned no ticket")
	}

	if !s.Verify(tok, OpUpload, "sid-1", "/tmp/report.csv") {
		t.Fatal("the ticket did not verify for the scope it was signed for")
	}
	for _, tc := range []struct {
		name string
		op   string
		sid  string
		path string
	}{
		{"another operation", OpDownload, "sid-1", "/tmp/report.csv"},
		{"another session", OpUpload, "sid-2", "/tmp/report.csv"},
		{"another path", OpUpload, "sid-1", "/etc/shadow"},
		{"a path the ticket merely contains", OpUpload, "sid-1", "/tmp/report.csv/x"},
	} {
		if s.Verify(tok, tc.op, tc.sid, tc.path) {
			t.Errorf("the ticket verified for %s", tc.name)
		}
	}
}

// TestAnotherKeyCannotForgeATicket pins that the signature is the gate: a
// ticket is not a payload a caller can rewrite, and a second instance (with a
// different random key) does not accept the first instance's tickets.
func TestAnotherKeyCannotForgeATicket(t *testing.T) {
	issuer := mustSigner(t)
	other := mustSigner(t)
	tok := issuer.Sign(OpUpload, "sid-1", "/tmp/x", time.Minute)
	if other.Verify(tok, OpUpload, "sid-1", "/tmp/x") {
		t.Fatal("a ticket minted with one key verified under another")
	}

	// A payload edited in place (same signature) must fail too.
	body, mac, _ := strings.Cut(tok, ".")
	forged := body[:len(body)-1] + "x" + "." + mac
	if issuer.Verify(forged, OpUpload, "sid-1", "/tmp/x") {
		t.Fatal("a tampered payload verified")
	}
	if issuer.Verify("not-a-ticket", OpUpload, "sid-1", "/tmp/x") {
		t.Fatal("a malformed token verified")
	}
	if issuer.Verify("", OpUpload, "sid-1", "/tmp/x") {
		t.Fatal("an empty token verified")
	}
}

// TestTicketsExpire pins the other half of the scope: a URL handed out once is
// not a permanent credential, so one that escaped into a log or a transcript
// stops working without anybody rotating the deployment token.
func TestTicketsExpire(t *testing.T) {
	s := mustSigner(t)
	tok := s.Sign(OpDownload, "sid-1", "/tmp/x", -time.Second)
	if s.Verify(tok, OpDownload, "sid-1", "/tmp/x") {
		t.Fatal("a ticket with a past expiry verified")
	}
}

// TestNilSignerDoesNothing pins the unconfigured case: an instance without HTTP
// auth, or a build that never wire a signer, must keep working exactly as it
// did. Sign returns no ticket; Verify refuses rather than panicking.
func TestNilSignerDoesNothing(t *testing.T) {
	var s *Signer
	if got := s.Sign(OpUpload, "sid-1", "/tmp/x", time.Minute); got != "" {
		t.Fatalf("a nil signer minted %q", got)
	}
	if s.Verify("anything", OpUpload, "sid-1", "/tmp/x") {
		t.Fatal("a nil signer verified a token")
	}
}
