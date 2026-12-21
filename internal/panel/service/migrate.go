package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

const (
	settingMigrateToken = "migrate.token"
	// MigrationTokenTTL is how long a one-time panel migration token stays valid.
	MigrationTokenTTL = 15 * time.Minute
)

// ErrMigrationTokenInvalid is returned when a migration pull/commit token is missing, expired,
// revoked, already committed or does not match.
var ErrMigrationTokenInvalid = errors.New("invalid or expired migration token")

func init() {
	secretSettings[settingMigrateToken] = true
}

// MigrationTokenInput configures what a pull-migration snapshot includes.
type MigrationTokenInput struct {
	KeepRemoteNodes bool `json:"keepRemoteNodes"`
	IncludeCerts    bool `json:"includeCerts"`
}

// MigrationStatus describes the state of the active or most recently committed migration token.
type MigrationStatus struct {
	Active          bool   `json:"active"`
	ExpiresAt       int64  `json:"expiresAt,omitempty"`
	KeepRemoteNodes bool   `json:"keepRemoteNodes,omitempty"`
	IncludeCerts    bool   `json:"includeCerts,omitempty"`
	PulledAt        int64  `json:"pulledAt,omitempty"`
	CommittedAt     int64  `json:"committedAt,omitempty"`
	NewIP           string `json:"newIp,omitempty"`
}

type migrationTokenRecord struct {
	Hash            string `json:"hash,omitempty"`
	CreatedAt       int64  `json:"createdAt"`
	ExpiresAt       int64  `json:"expiresAt"`
	KeepRemoteNodes bool   `json:"keepRemoteNodes,omitempty"`
	IncludeCerts    bool   `json:"includeCerts,omitempty"`
	PulledAt        int64  `json:"pulledAt,omitempty"`
	CommittedAt     int64  `json:"committedAt,omitempty"`
	NewIP           string `json:"newIp,omitempty"`
}

func hashMigrationSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func (s *Service) loadMigrationRecord(ctx context.Context, q store.DBTX) (*migrationTokenRecord, error) {
	raw, ok, err := store.GetSetting(ctx, q, settingMigrateToken)
	if err != nil {
		return nil, err
	}
	if !ok || strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var rec migrationTokenRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return nil, nil
	}
	return &rec, nil
}

func (s *Service) migrationStatusFrom(rec *migrationTokenRecord) MigrationStatus {
	if rec == nil {
		return MigrationStatus{}
	}
	now := s.now().Unix()
	active := rec.Hash != "" && rec.CommittedAt == 0 && now < rec.ExpiresAt
	return MigrationStatus{
		Active:          active,
		ExpiresAt:       rec.ExpiresAt,
		KeepRemoteNodes: rec.KeepRemoteNodes,
		IncludeCerts:    rec.IncludeCerts,
		PulledAt:        rec.PulledAt,
		CommittedAt:     rec.CommittedAt,
		NewIP:           rec.NewIP,
	}
}

// CreateMigrationToken generates a fresh one-time migration secret (valid for MigrationTokenTTL)
// and stores only its SHA-256 hash alongside the snapshot options.
func (s *Service) CreateMigrationToken(ctx context.Context, actor Actor, in MigrationTokenInput) (string, MigrationStatus, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", MigrationStatus{}, err
	}
	secret := base64.RawURLEncoding.EncodeToString(raw[:])
	now := s.now()
	rec := migrationTokenRecord{
		Hash:            hashMigrationSecret(secret),
		CreatedAt:       now.Unix(),
		ExpiresAt:       now.Add(MigrationTokenTTL).Unix(),
		KeepRemoteNodes: in.KeepRemoteNodes,
		IncludeCerts:    in.IncludeCerts,
	}
	encoded, err := json.Marshal(rec)
	if err != nil {
		return "", MigrationStatus{}, err
	}
	err = s.mutate(ctx, change{
		actor:  actor,
		action: "migrate.token.create",
		entity: "setting",
		diff: map[string]any{
			"keepRemoteNodes": in.KeepRemoteNodes,
			"includeCerts":    in.IncludeCerts,
			"expiresAt":       rec.ExpiresAt,
		},
	}, func(tx store.DBTX) error {
		return store.SetSetting(ctx, tx, settingMigrateToken, string(encoded))
	})
	if err != nil {
		return "", MigrationStatus{}, err
	}
	return secret, s.migrationStatusFrom(&rec), nil
}

// MigrationTokenStatus returns the current migration token state.
func (s *Service) MigrationTokenStatus(ctx context.Context) (MigrationStatus, error) {
	rec, err := s.loadMigrationRecord(ctx, s.st.DB)
	if err != nil {
		return MigrationStatus{}, err
	}
	return s.migrationStatusFrom(rec), nil
}

// RevokeMigrationToken clears any active migration token.
func (s *Service) RevokeMigrationToken(ctx context.Context, actor Actor) error {
	return s.mutate(ctx, change{actor: actor, action: "migrate.token.revoke", entity: "setting"}, func(tx store.DBTX) error {
		return store.SetSetting(ctx, tx, settingMigrateToken, "")
	})
}

// VerifyMigrationPull validates a migration bearer secret, records pull time and returns the
// snapshot options configured when the token was issued.
func (s *Service) VerifyMigrationPull(ctx context.Context, secret string) (MigrationStatus, error) {
	secret = strings.TrimSpace(secret)
	if len(secret) < 16 {
		return MigrationStatus{}, ErrMigrationTokenInvalid
	}
	gotHash := hashMigrationSecret(secret)
	var out MigrationStatus
	err := s.mutate(ctx, change{actor: ActorSystem, action: "migrate.pull", entity: "setting"}, func(tx store.DBTX) error {
		rec, err := s.loadMigrationRecord(ctx, tx)
		if err != nil {
			return err
		}
		if rec == nil || rec.Hash == "" || rec.CommittedAt != 0 || s.now().Unix() >= rec.ExpiresAt {
			return ErrMigrationTokenInvalid
		}
		if subtle.ConstantTimeCompare([]byte(rec.Hash), []byte(gotHash)) != 1 {
			return ErrMigrationTokenInvalid
		}
		rec.PulledAt = s.now().Unix()
		encoded, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if err := store.SetSetting(ctx, tx, settingMigrateToken, string(encoded)); err != nil {
			return err
		}
		out = s.migrationStatusFrom(rec)
		return nil
	})
	return out, err
}

// CommitMigrationOutcome summarizes what CommitMigration did on the source panel.
type CommitMigrationOutcome struct {
	BotPaused       bool
	KeepRemoteNodes bool
}

// CommitMigration marks the migration token as consumed (one-time) and pauses the local Telegram
// bot so the new server takes over cleanly without getUpdates 409 conflicts.
func (s *Service) CommitMigration(ctx context.Context, secret, newIP string) (CommitMigrationOutcome, error) {
	secret = strings.TrimSpace(secret)
	if len(secret) < 16 {
		return CommitMigrationOutcome{}, ErrMigrationTokenInvalid
	}
	newIP = strings.TrimSpace(newIP)
	if newIP != "" && net.ParseIP(newIP) == nil {
		newIP = ""
	}
	gotHash := hashMigrationSecret(secret)
	var out CommitMigrationOutcome
	err := s.mutate(ctx, change{
		actor:  ActorSystem,
		action: "migrate.commit",
		entity: "setting",
		diff:   map[string]any{"newIp": newIP},
	}, func(tx store.DBTX) error {
		rec, err := s.loadMigrationRecord(ctx, tx)
		if err != nil {
			return err
		}
		if rec == nil || rec.Hash == "" || rec.CommittedAt != 0 || s.now().Unix() >= rec.ExpiresAt {
			return ErrMigrationTokenInvalid
		}
		if subtle.ConstantTimeCompare([]byte(rec.Hash), []byte(gotHash)) != 1 {
			return ErrMigrationTokenInvalid
		}
		out.KeepRemoteNodes = rec.KeepRemoteNodes
		rec.Hash = ""
		rec.CommittedAt = s.now().Unix()
		rec.NewIP = newIP
		encoded, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if err := store.SetSetting(ctx, tx, settingMigrateToken, string(encoded)); err != nil {
			return err
		}
		tok, ok, err := store.GetSetting(ctx, tx, SettingBotToken)
		if err != nil {
			return err
		}
		if ok && strings.TrimSpace(tok) != "" {
			if err := store.SetSetting(ctx, tx, SettingBotPaused, "true"); err != nil {
				return err
			}
			out.BotPaused = true
		}
		return nil
	})
	return out, err
}

// MigrationPanelURL returns the HTTPS base URL (including fixed web.path) for pull migration,
// falling back to the local node domain when web.domain/sub.domain are unset.
func (s *Service) MigrationPanelURL(ctx context.Context) (string, error) {
	u, err := s.WebURL(ctx)
	if err != nil || u != "" {
		return u, err
	}
	path, err := s.WebPath(ctx)
	if err != nil || path == "" {
		return "", err
	}
	nodes, err := s.Nodes(ctx)
	if err != nil {
		return "", err
	}
	for _, n := range nodes {
		if n.Local && strings.TrimSpace(n.Domain) != "" {
			dom := strings.TrimSpace(n.Domain)
			if port := s.webPort(ctx); port != "" && port != "443" {
				dom += ":" + port
			}
			return "https://" + dom + path, nil
		}
	}
	return "", nil
}

// PanelFallbackIP returns a best-effort literal IP address of this panel server so a new host
// can still pull the migration snapshot even if DNS A records were switched in advance.
func (s *Service) PanelFallbackIP(ctx context.Context) string {
	for _, key := range []string{SettingWebAddress, SettingSubAddress} {
		if v, _ := s.Setting(ctx, key, ""); net.ParseIP(strings.TrimSpace(v)) != nil {
			return strings.TrimSpace(v)
		}
	}
	if gw, _ := s.Setting(ctx, SettingGatewayAddr, ""); gw != "" {
		if host, _, err := net.SplitHostPort(strings.TrimSpace(gw)); err == nil {
			if ip := net.ParseIP(host); ip != nil && !ip.IsLoopback() && !ip.IsUnspecified() {
				return ip.String()
			}
		}
	}
	nodes, err := s.Nodes(ctx)
	if err == nil {
		for _, n := range nodes {
			if !n.Local {
				continue
			}
			addrs, err := s.Addresses(ctx, n.ID)
			if err != nil {
				continue
			}
			for _, a := range addrs {
				if a.IsPrimary && net.ParseIP(a.IP) != nil {
					return a.IP
				}
			}
			for _, a := range addrs {
				if net.ParseIP(a.IP) != nil {
					return a.IP
				}
			}
		}
	}
	return ""
}

// PanelCertFingerprint reads the leaf TLS certificate currently served for host from web/tls or
// node/web/tls under dataDir and returns its lowercase SHA-256 hex digest (or "" if not found).
func PanelCertFingerprint(dataDir, host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if dataDir == "" || host == "" || strings.Contains(host, "..") || strings.ContainsAny(host, `/\`) {
		return ""
	}
	for _, rel := range []string{
		filepath.Join("web", "tls", host, "fullchain.pem"),
		filepath.Join("node", "web", "tls", host, "fullchain.pem"),
	} {
		raw, err := os.ReadFile(filepath.Join(dataDir, rel))
		if err != nil {
			continue
		}
		for len(raw) > 0 {
			var block *pem.Block
			block, raw = pem.Decode(raw)
			if block == nil {
				break
			}
			if block.Type == "CERTIFICATE" && len(block.Bytes) > 0 {
				sum := sha256.Sum256(block.Bytes)
				return hex.EncodeToString(sum[:])
			}
		}
	}
	return ""
}
