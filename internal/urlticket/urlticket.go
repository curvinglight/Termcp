// Package urlticket mints short-lived, signed capabilities for the two file
// transfer HTTP routes.
//
// The problem it solves is not cryptographic, it is an addressing one. An agent
// driving a REMOTE termcp instance over MCP may hold no HTTP credential at all:
// its MCP client was configured with the deployment token once and never shows
// it to the model. The instance can still hand that agent an upload_url for a
// file it must send, but the URL sits behind the same auth middleware as every
// other surface and answers 401. Inlining the bytes into an MCP argument is the
// only remaining route, and it is bounded by the message size — the case this
// package exists to retire.
//
// A ticket is a narrow answer: it names one operation, one session and one
// remote path, and it expires. It is not the deployment token — it cannot list
// sessions, open a shell or reach another path, and a leaked URL stops working
// on its own. The signing key is random per process, so a ticket does not
// survive a restart and cannot be replayed against another instance.
package urlticket

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// The two operations a ticket can authorize. They are also the last path
// segment of the routes they are for, so a ticket and the request it belongs to
// are compared in the same vocabulary.
const (
	OpUpload   = "upload"
	OpDownload = "download"
)

// Signer signs and verifies tickets. It is safe for concurrent use: the key is
// written once at construction and only read afterwards.
type Signer struct {
	key []byte
}

// NewSigner makes a signer with a fresh random key. The key is deliberately not
// derived from the deployment token: a ticket is a different credential with a
// different lifetime, and rotating one must not rotate the other.
func NewSigner() (*Signer, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate ticket key: %w", err)
	}
	return &Signer{key: key}, nil
}

// claims is the signed payload. JSON, not a delimiter-joined string: a remote
// path is the caller's bytes, and a path containing the delimiter would make
// one ticket verify as another.
type claims struct {
	Op      string `json:"op"`
	Session string `json:"sid"`
	Path    string `json:"path"`
	Expires int64  `json:"exp"`
}

// Sign returns a ticket for one operation on one path in one session. An empty
// string means the ticket could not be built (a nil signer or an unencodable
// payload); callers treat that as "no ticket" and fall back to the ordinary
// credential, never as permission.
func (s *Signer) Sign(op, sessionID, path string, ttl time.Duration) string {
	if s == nil || len(s.key) == 0 {
		return ""
	}
	body, err := json.Marshal(claims{
		Op:      op,
		Session: sessionID,
		Path:    path,
		Expires: time.Now().Add(ttl).Unix(),
	})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(body) + "." +
		base64.RawURLEncoding.EncodeToString(s.mac(body))
}

// Verify reports whether token is a ticket this signer minted for exactly this
// operation, session and path, and whether it has not expired.
//
// The comparison is on values, not on the token's shape alone: a ticket for
// /tmp/a copied onto a request for /etc/shadow, or for another session, or for
// a download replayed as an upload, fails here. Expiry is checked last so a
// forged token fails the signature test first.
func (s *Signer) Verify(token, op, sessionID, path string) bool {
	if s == nil || token == "" {
		return false
	}
	encBody, encMAC, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	body, err := base64.RawURLEncoding.DecodeString(encBody)
	if err != nil {
		return false
	}
	mac, err := base64.RawURLEncoding.DecodeString(encMAC)
	if err != nil || !hmac.Equal(mac, s.mac(body)) {
		return false
	}
	var c claims
	if err := json.Unmarshal(body, &c); err != nil {
		return false
	}
	if c.Op != op || c.Session != sessionID || c.Path != path {
		return false
	}
	return time.Now().Unix() <= c.Expires
}

func (s *Signer) mac(body []byte) []byte {
	h := hmac.New(sha256.New, s.key)
	h.Write(body)
	return h.Sum(nil)
}
