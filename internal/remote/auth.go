package remote

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/secret"
)

const (
	authTimeout        = 2 * time.Second
	maxAuthFrameBytes  = 1024
	frameAuthHello     = "auth_hello"
	frameAuthChallenge = "auth_challenge"
	frameAuthProof     = "auth_proof"
	frameAuthVerified  = "auth_verified"
	codeAuthRequired   = "auth_required"
	codeAuthMismatch   = "auth_mismatch"
	codeAuthMissing    = "auth_missing"
	codeAuthIncomplete = "auth_incomplete"
)

type authFrame struct {
	Type      string `json:"t"`
	Code      string `json:"code,omitempty"`
	Challenge []byte `json:"challenge,omitempty"`
	Proof     []byte `json:"proof,omitempty"`
}

// authError translates only known codes. Handshake frames are untrusted and their text is
// never reflected in operator output.
type authError string

func (e authError) Error() string {
	switch e {
	case codeAuthRequired:
		return "runner authentication required: the dispatcher has no shared secret"
	case codeAuthMissing:
		return "runner authentication required: the runner service has no shared secret or does not support authentication"
	case codeAuthMismatch:
		return "runner authentication failed: shared secrets do not match"
	default:
		return "runner authentication failed: handshake did not complete"
	}
}

func readAuth(lr *lineReader) (authFrame, error) {
	line, err := lr.nextWithin(maxAuthFrameBytes)
	if err != nil {
		return authFrame{}, err
	}
	var frame authFrame
	err = json.Unmarshal(line, &frame)
	return frame, err
}

// proof uses distinct messages for the two roles and includes the fresh challenges in fixed
// dispatcher-then-service order. The role is always supplied by the local caller.
func proof(key secret.Value, role string, dispatcher, service []byte) []byte {
	mac := hmac.New(sha256.New, []byte(key.Reveal()))
	// The standard library hash.Hash Write contract guarantees a nil error.
	_, _ = mac.Write([]byte("pneumatube/runner-auth/v1/" + role + "\x00"))
	_, _ = mac.Write(dispatcher)
	_, _ = mac.Write(service)
	return mac.Sum(nil)
}

// authenticate is the dispatcher's side. The caller sets the execution or probe deadlines
// after this returns, so the two-second prelude cannot extend either operation's timeout.
func (c *Client) authenticate(lr *lineReader, w *frameWriter, deadline time.Time) error {
	if c.secret.IsEmpty() {
		return nil
	}
	w.deadline = minDeadline(deadline, time.Now().Add(authTimeout))
	defer func() { w.deadline = time.Time{} }()
	if err := w.conn.SetReadDeadline(w.deadline); err != nil {
		return authError(codeAuthIncomplete)
	}
	nonce := make([]byte, sha256.Size)
	_, _ = rand.Read(nonce) // crypto/rand.Read fills the nonce or terminates the process
	if err := w.write(authFrame{Type: frameAuthHello, Challenge: nonce}); err != nil {
		return authError(codeAuthIncomplete)
	}
	challenge, err := readAuth(lr)
	if err != nil {
		return authError(codeAuthIncomplete)
	}
	if challenge.Type == frameFailed {
		if challenge.Code == codeBadFrame { // a version 1 service predating authentication
			return authError(codeAuthMissing)
		}
		return authError(challenge.Code)
	}
	if challenge.Type != frameAuthChallenge || len(challenge.Challenge) != sha256.Size {
		return authError(codeAuthIncomplete)
	}
	if writeErr := w.write(authFrame{Type: frameAuthProof, Proof: proof(c.secret, "dispatcher", nonce, challenge.Challenge)}); writeErr != nil {
		return authError(codeAuthIncomplete)
	}
	verified, err := readAuth(lr)
	if err != nil {
		return authError(codeAuthIncomplete)
	}
	if verified.Type == frameFailed {
		return authError(verified.Code)
	}
	if verified.Type != frameAuthVerified {
		return authError(codeAuthIncomplete)
	}
	if !hmac.Equal(verified.Proof, proof(c.secret, "service", nonce, challenge.Challenge)) {
		return authError(codeAuthMismatch)
	}
	return nil
}

func (s *Service) authenticate(lr *lineReader, w *frameWriter) bool {
	w.deadline = time.Now().Add(authTimeout)
	defer func() { w.deadline = time.Time{} }()
	if err := w.conn.SetReadDeadline(w.deadline); err != nil {
		return false
	}
	hello, err := readAuth(lr)
	switch {
	case errors.Is(err, errFrameTooLarge):
		s.refuseAuth(w, codeAuthRequired)
		return false
	case err != nil:
		s.refuseAuth(w, codeAuthIncomplete)
		return false
	case hello.Type != frameAuthHello:
		s.refuseAuth(w, codeAuthRequired)
		return false
	case len(hello.Challenge) != sha256.Size:
		s.refuseAuth(w, codeAuthIncomplete)
		return false
	}
	nonce := make([]byte, sha256.Size)
	_, _ = rand.Read(nonce)
	if writeErr := w.write(authFrame{Type: frameAuthChallenge, Challenge: nonce}); writeErr != nil {
		return false
	}
	claim, err := readAuth(lr)
	if err != nil || claim.Type != frameAuthProof {
		s.refuseAuth(w, codeAuthIncomplete)
		return false
	}
	if !hmac.Equal(claim.Proof, proof(s.secret, "dispatcher", hello.Challenge, nonce)) {
		s.refuseAuth(w, codeAuthMismatch)
		return false
	}
	answer := authFrame{Type: frameAuthVerified, Proof: proof(s.secret, "service", hello.Challenge, nonce)}
	return w.write(answer) == nil
}

func (s *Service) refuseAuth(w *frameWriter, code string) {
	s.log.Debug("runner connection refused", "reason", authError(code))
	// The peer may already be gone. The reason contains only local, fixed text.
	_ = w.write(serviceFrame{Type: frameFailed, Code: code, Message: authError(code).Error()})
}

func minDeadline(a, b time.Time) time.Time {
	if !a.IsZero() && a.Before(b) {
		return a
	}
	return b
}

// IsAuthRefusal reports a rejection that retrying with the same configuration cannot fix.
func IsAuthRefusal(err error) bool {
	var refusal authError
	if !errors.As(err, &refusal) {
		return false
	}
	switch refusal {
	case codeAuthRequired, codeAuthMissing, codeAuthMismatch:
		return true
	default:
		return false
	}
}

func authenticationRefusal(code string) error {
	switch code {
	case codeAuthRequired, codeAuthMissing, codeAuthMismatch, codeAuthIncomplete:
		return fmt.Errorf("%w: %w", ErrUnavailable, authError(code))
	default:
		return nil
	}
}
