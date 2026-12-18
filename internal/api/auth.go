package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/protocol"
)

// DefaultMaxHMACSkew is the ±5 minute anti-replay window for hook and cluster HMAC handshakes.
const DefaultMaxHMACSkew = 5 * time.Minute

// CheckBearer validates the Authorization: Bearer <token> header (and optional ?token= on WebSocket).
func CheckBearer(r *http.Request, expectedToken string, allowQueryFallback bool) bool {
	if expectedToken == "" {
		return true
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		got := strings.TrimSpace(auth[7:])
		return subtle.ConstantTimeCompare([]byte(got), []byte(expectedToken)) == 1
	}
	if allowQueryFallback {
		if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
			return subtle.ConstantTimeCompare([]byte(q), []byte(expectedToken)) == 1
		}
	}
	return false
}

// ComputeHMAC returns "sha256=<hex>" for message signed with secret.
func ComputeHMAC(secret, message string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(message))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifyHMAC checks timestamp freshness (±maxSkew) and constant-time HMAC-SHA256 signature.
func VerifyHMAC(secret, message, sigHeader, tsHeader string, now time.Time, maxSkew time.Duration) error {
	if strings.TrimSpace(secret) == "" {
		return errors.New("hmac secret not configured")
	}
	tsSec, err := strconv.ParseInt(strings.TrimSpace(tsHeader), 10, 64)
	if err != nil {
		return errors.New("invalid timestamp header")
	}
	if maxSkew <= 0 {
		maxSkew = DefaultMaxHMACSkew
	}
	diff := now.Sub(time.Unix(tsSec, 0))
	if diff < 0 {
		diff = -diff
	}
	if diff > maxSkew {
		return fmt.Errorf("timestamp outside allowed skew (%s)", maxSkew)
	}

	got := strings.TrimSpace(sigHeader)
	if !strings.HasPrefix(got, "sha256=") {
		return errors.New("signature must start with sha256=")
	}
	want := ComputeHMAC(secret, message)
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return errors.New("signature mismatch")
	}
	return nil
}

// IsLoopbackAddr reports whether r.RemoteAddr originates from localhost (127.0.0.1 / ::1).
func IsLoopbackAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func (s *Server) requireClientAuth(next http.HandlerFunc, allowQueryFallback bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !CheckBearer(r, s.authToken, allowQueryFallback) {
			writeError(w, http.StatusUnauthorized, protocol.ErrUnauthorized, "invalid or missing bearer token", nil)
			return
		}
		next(w, r)
	}
}
