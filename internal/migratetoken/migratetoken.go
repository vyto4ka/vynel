// Package migratetoken encodes a one-time panel migration token in a single copyable string
// so a new server can pull a migration snapshot and coordinate Telegram bot handoff.
package migratetoken

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

const prefix = "vynm1."

// Token holds everything the new panel server needs to fetch a migration snapshot from the
// source panel and commit the handoff.
type Token struct {
	URL        string `json:"u"`            // panel base URL including secret path (e.g. https://host/secret/)
	IP         string `json:"ip,omitempty"` // fallback IP of the source panel if DNS already moved
	CertSHA256 string `json:"f,omitempty"`  // optional pinned leaf TLS certificate sha256 (64 hex chars)
	Secret     string `json:"t"`            // one-time bearer secret
}

// Encode returns the string form of the migration token.
func (t Token) Encode() string {
	t.CertSHA256 = strings.ToLower(strings.TrimSpace(t.CertSHA256))
	t.URL = strings.TrimSpace(t.URL)
	t.IP = strings.TrimSpace(t.IP)
	b, _ := json.Marshal(t)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// Parse decodes and validates a migration token string.
func Parse(s string) (Token, error) {
	var t Token
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, prefix) {
		return t, errors.New("not a panel migration token")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, prefix))
	if err != nil {
		return t, fmt.Errorf("migration token: %w", err)
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return t, fmt.Errorf("migration token: %w", err)
	}
	t.URL = strings.TrimSpace(t.URL)
	u, err := url.Parse(t.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return t, fmt.Errorf("migration token: bad panel URL %q", t.URL)
	}
	if u.User != nil {
		return t, errors.New("migration token: userinfo in URL is not allowed")
	}
	t.IP = strings.TrimSpace(t.IP)
	if t.IP != "" && net.ParseIP(t.IP) == nil {
		return t, fmt.Errorf("migration token: bad fallback IP %q", t.IP)
	}
	t.CertSHA256 = strings.ToLower(strings.TrimSpace(t.CertSHA256))
	if t.CertSHA256 != "" {
		if len(t.CertSHA256) != 64 {
			return t, errors.New("migration token: bad certificate fingerprint length")
		}
		if _, err := hex.DecodeString(t.CertSHA256); err != nil {
			return t, errors.New("migration token: bad certificate fingerprint")
		}
	}
	if len(t.Secret) < 16 {
		return t, errors.New("migration token is incomplete")
	}
	return t, nil
}
