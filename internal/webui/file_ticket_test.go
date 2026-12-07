package webui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/open-mcp-ai/termcp/internal/auth"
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

// TestVerifyFileTicketIsScopedToItsRoute pins the auth-side scope: the ticket is
// parsed out of the SAME request it authorizes, and every part of it must match
// — operation, session and remote path. A ticket that verified after any of
// those were swapped would be a capability the caller could redirect.
func TestVerifyFileTicketIsScopedToItsRoute(t *testing.T) {
	signer := testTicketSigner(t)
	h := &Handler{URLTickets: signer}
	const sid, path = "sid-1", "/tmp/report.csv"
	upload := signer.Sign(urlticket.OpUpload, sid, path, time.Minute)
	download := signer.Sign(urlticket.OpDownload, sid, path, time.Minute)
	// A path with a space proves the query encoding and the signed value are the
	// same bytes; the ticket signs the decoded path, and ?path= re-encodes it.
	const spaced = "/tmp/a b.csv"
	spacedTicket := signer.Sign(urlticket.OpUpload, sid, spaced, time.Minute)
	esc := url.QueryEscape

	cases := []struct {
		name, method, target string
		want                 bool
	}{
		{"upload POST", http.MethodPost, "/api/sessions/" + sid + "/files/upload?path=" + esc(path) + "&ticket=" + upload, true},
		{"upload PUT (curl -T)", http.MethodPut, "/api/sessions/" + sid + "/files/upload?path=" + esc(path) + "&ticket=" + upload, true},
		{"download GET", http.MethodGet, "/api/sessions/" + sid + "/files/download?path=" + esc(path) + "&ticket=" + download, true},
		{"download HEAD", http.MethodHead, "/api/sessions/" + sid + "/files/download?path=" + esc(path) + "&ticket=" + download, true},
		{"a download ticket as an upload", http.MethodPost, "/api/sessions/" + sid + "/files/upload?path=" + esc(path) + "&ticket=" + download, false},
		{"an upload ticket on a download", http.MethodGet, "/api/sessions/" + sid + "/files/download?path=" + esc(path) + "&ticket=" + upload, false},
		{"another path", http.MethodPost, "/api/sessions/" + sid + "/files/upload?path=" + esc("/etc/shadow") + "&ticket=" + upload, false},
		{"another session", http.MethodPost, "/api/sessions/other/files/upload?path=" + esc(path) + "&ticket=" + upload, false},
		{"a path with a space", http.MethodPost, "/api/sessions/" + sid + "/files/upload?path=" + esc(spaced) + "&ticket=" + spacedTicket, true},
		{"a path outside the transfer routes", http.MethodPost, "/api/sessions?ticket=" + upload, false},
		{"the file list route", http.MethodGet, "/api/sessions/" + sid + "/files?path=" + esc(path) + "&ticket=" + upload, false},
		{"no ticket", http.MethodPost, "/api/sessions/" + sid + "/files/upload?path=" + esc(path), false},
		{"no path", http.MethodPost, "/api/sessions/" + sid + "/files/upload?ticket=" + upload, false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		if got := h.VerifyFileTicket(req); got != tc.want {
			t.Errorf("%s: VerifyFileTicket = %v, want %v", tc.name, got, tc.want)
		}
	}

	// A handler with no signer (auth disabled, or a test that never wired one)
	// accepts nothing.
	if (&Handler{}).VerifyFileTicket(httptest.NewRequest(http.MethodPost,
		"/api/sessions/"+sid+"/files/upload?path="+esc(path)+"&ticket="+upload, nil)) {
		t.Error("a handler without a signer verified a ticket")
	}
}

// TestUploadRouteAnswersBothMethods pins that `curl -T` (PUT) and
// `curl --data-binary` (POST) reach the same upload handler. The help used to
// print `curl -T` while the route registered POST only, so the documented
// command answered 404 after the caller had already solved the credential
// problem — a second failure that read as a wrong URL.
func TestUploadRouteAnswersBothMethods(t *testing.T) {
	if testing.Short() {
		t.Skip("starts an SSH server")
	}
	p := newRestProbe(t, nil, nil)
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		dst := filepath.Join(t.TempDir(), strings.ToLower(method)+".txt")
		body := "uploaded with " + method
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(method,
			"/api/sessions/"+p.sess.ID+"/files/upload?path="+url.QueryEscape(dst),
			strings.NewReader(body))
		p.mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s upload = %d, want 200: %s", method, rr.Code, rr.Body)
		}
		if got, err := os.ReadFile(dst); err != nil || string(got) != body {
			t.Errorf("%s upload wrote %q, %v; want %q", method, got, err, body)
		}
	}
}

// TestATransferTicketAloneOpensItsRoute is the end-to-end half: a request with
// no deployment token, carrying only the ticket the tool handed out, passes the
// auth middleware and moves bytes. The same middleware still refuses the
// session list and the same route without a ticket, so the ticket is a route
// credential, not a second deployment token.
func TestATransferTicketAloneOpensItsRoute(t *testing.T) {
	if testing.Short() {
		t.Skip("starts an SSH server")
	}
	p := newRestProbe(t, nil, nil)
	signer := testTicketSigner(t)
	p.handler.URLTickets = signer
	v, err := auth.NewVerifier("deployment-token", "")
	if err != nil {
		t.Fatal(err)
	}
	guarded := auth.Middleware(v, p.mux, auth.WithTicketCheck(p.handler.VerifyFileTicket))

	dst := filepath.Join(t.TempDir(), "from-the-agent.txt")
	tok := signer.Sign(urlticket.OpUpload, p.sess.ID, dst, time.Minute)
	upload := "/api/sessions/" + p.sess.ID + "/files/upload?path=" + url.QueryEscape(dst) + "&ticket=" + url.QueryEscape(tok)

	rr := httptest.NewRecorder()
	guarded.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, upload, strings.NewReader("from the agent")))
	if rr.Code != http.StatusOK {
		t.Fatalf("a ticketed upload = %d, want 200: %s", rr.Code, rr.Body)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "from the agent" {
		t.Fatalf("the ticketed upload wrote %q, %v", got, err)
	}

	// Without the ticket the same route is still 401.
	rr = httptest.NewRecorder()
	guarded.ServeHTTP(rr, httptest.NewRequest(http.MethodPost,
		"/api/sessions/"+p.sess.ID+"/files/upload?path="+url.QueryEscape(dst), strings.NewReader("no ticket")))
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("an unticketed upload = %d, want 401", rr.Code)
	}

	// And the ticket does not reach anything else.
	for _, target := range []string{
		"/api/sessions?ticket=" + url.QueryEscape(tok),
		"/api/sessions/" + p.sess.ID + "/files?path=" + url.QueryEscape(dst) + "&ticket=" + url.QueryEscape(tok),
	} {
		rr = httptest.NewRecorder()
		guarded.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, target, nil))
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("GET %s with a file ticket = %d, want 401", target, rr.Code)
		}
	}
}
