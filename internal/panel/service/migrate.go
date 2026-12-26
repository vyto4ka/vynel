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
	Snapshot        string `json:"-"`
	Active          bool   `json:"active"`
	ExpiresAt       int64  `json:"expiresAt,omitempty"`
	KeepRemoteNodes bool   `json:"keepRemoteNodes,omitempty"`
	IncludeCerts    bool   `json:"includeCerts,omitempty"`
	PulledAt        int64  `json:"pulledAt,omitempty"`
	CommittedAt     int64  `json:"committedAt,omitempty"`
	NewIP           string `json:"newIp,omitempty"`
}

type migrationTokenRecord struct {
	Hash            string         `json:"hash,omitempty"`
	CreatedAt       int64          `json:"createdAt"`
	ExpiresAt       int64          `json:"expiresAt"`
	KeepRemoteNodes bool           `json:"keepRemoteNodes,omitempty"`
	IncludeCerts    bool           `json:"includeCerts,omitempty"`
	PulledAt        int64          `json:"pulledAt,omitempty"`
	CommittedAt     int64          `json:"committedAt,omitempty"`
	NewIP           string         `json:"newIp,omitempty"`
	Gateway         string         `json:"gateway,omitempty"`
	Switched        map[int64]bool `json:"switched,omitempty"`
	BotPaused       bool           `json:"botPaused,omitempty"`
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
		if err := cancelHandoff(ctx, tx); err != nil {
			return err
		}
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
		if err := cancelHandoff(ctx, tx); err != nil {
			return err
		}
		return store.SetSetting(ctx, tx, settingMigrateToken, "")
	})
}

func cancelHandoff(ctx context.Context, tx store.DBTX) error {
	_, _, phase, err := store.Handoff(ctx, tx)
	if err != nil {
		return err
	}
	if phase == "committed" || phase == "standby" {
		return invalid("панель не владеет данными после переезда")
	}
	return store.ClearHandoff(ctx, tx)
}

// VerifyMigrationPull validates a migration bearer secret, records pull time and returns the
// snapshot options configured when the token was issued.
func (s *Service) VerifyMigrationPull(ctx context.Context, secret string) (MigrationStatus, error) {
	secret = strings.TrimSpace(secret)
	if len(secret) < 16 {
		return MigrationStatus{}, ErrMigrationTokenInvalid
	}
	// Drain in-flight deliveries before freezing their queue for the snapshot.
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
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
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return err
		}
		snapshot := hex.EncodeToString(id[:])
		if err := store.FreezeWrites(ctx, tx, snapshot, rec.ExpiresAt); err != nil {
			if errors.Is(err, store.ErrWritesPaused) {
				return ErrMigrationTokenInvalid
			}
			return err
		}
		encoded, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if err := store.SetSetting(ctx, tx, settingMigrateToken, string(encoded)); err != nil {
			return err
		}
		out = s.migrationStatusFrom(rec)
		out.Snapshot = snapshot
		return nil
	})
	return out, err
}

// AbortMigrationPull releases only this failed preparation, leaving the token reusable.
func (s *Service) AbortMigrationPull(ctx context.Context, snapshot string) error {
	return s.st.Tx(ctx, func(q store.DBTX) error {
		ok, err := store.AbortFreeze(ctx, q, snapshot)
		if err != nil || !ok {
			return err
		}
		rec, err := s.loadMigrationRecord(ctx, q)
		if err != nil || rec == nil {
			return err
		}
		rec.PulledAt = 0
		return saveMigration(ctx, q, rec)
	})
}

// CommitMigrationOutcome summarizes what CommitMigration did on the source panel.
type CommitMigrationOutcome struct {
	BotPaused       bool
	KeepRemoteNodes bool
}

// MigrationTarget binds retries to one restored snapshot, installation and gateway.
type MigrationTarget struct {
	Snapshot    string `json:"snapshot"`
	Recipient   string `json:"recipient"`
	NewIP       string `json:"newIp"`
	GatewayAddr string `json:"gatewayAddr"`
}

// CommitMigration consumes the pull once. A lost response can be replayed only for the same target.
func (s *Service) CommitMigration(ctx context.Context, secret string, target MigrationTarget) (CommitMigrationOutcome, error) {
	var out CommitMigrationOutcome
	if len(secret) < 16 || len(target.Recipient) != 32 || target.Snapshot == "" || (target.NewIP != "" && net.ParseIP(target.NewIP) == nil) {
		return out, ErrMigrationTokenInvalid
	}
	gotHash := hashMigrationSecret(secret)
	err := s.st.Tx(ctx, func(tx store.DBTX) error {
		rec, err := s.loadMigrationRecord(ctx, tx)
		if err != nil {
			return err
		}
		if rec == nil || rec.PulledAt == 0 || subtle.ConstantTimeCompare([]byte(rec.Hash), []byte(gotHash)) != 1 {
			return ErrMigrationTokenInvalid
		}
		snapshot, recipient, phase, err := store.Handoff(ctx, tx)
		if err != nil {
			return err
		}
		if snapshot != target.Snapshot {
			return ErrMigrationTokenInvalid
		}
		out.KeepRemoteNodes = rec.KeepRemoteNodes
		if rec.CommittedAt != 0 {
			if phase != "committed" || target.Recipient != recipient || rec.NewIP != target.NewIP || rec.Gateway != target.GatewayAddr {
				return ErrMigrationTokenInvalid
			}
			out.BotPaused = rec.BotPaused
			return nil
		}
		if phase != "frozen" || s.now().Unix() >= rec.ExpiresAt {
			return ErrMigrationTokenInvalid
		}
		res, err := tx.ExecContext(ctx, `UPDATE migration_handoff SET phase='committed',recipient=? WHERE phase='frozen' AND deadline>unixepoch()`, target.Recipient)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrMigrationTokenInvalid
		}
		rec.CommittedAt = s.now().Unix()
		rec.NewIP, rec.Gateway = target.NewIP, target.GatewayAddr
		tok, _, err := store.GetSetting(ctx, tx, SettingBotToken)
		if err != nil {
			return err
		}
		if strings.TrimSpace(tok) != "" {
			if err := store.SetSetting(ctx, tx, SettingBotPaused, "true"); err != nil {
				return err
			}
			rec.BotPaused = true
			out.BotPaused = true
		}
		if err := saveMigration(ctx, tx, rec); err != nil {
			return err
		}
		diff, _ := json.Marshal(map[string]string{"newIp": target.NewIP})
		return store.AddAudit(ctx, tx, store.AuditEntry{Actor: ActorSystem.Kind, Action: "migrate.commit", Entity: "setting", Diff: string(diff)})
	})
	return out, err
}

func saveMigration(ctx context.Context, tx store.DBTX, rec *migrationTokenRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return store.SetSetting(ctx, tx, settingMigrateToken, string(data))
}

func (s *Service) SwitchedNodes(ctx context.Context) (map[int64]bool, error) {
	rec, err := s.loadMigrationRecord(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.CommittedAt == 0 {
		return nil, ErrMigrationTokenInvalid
	}
	return rec.Switched, nil
}

func (s *Service) MarkNodeSwitched(ctx context.Context, id int64) error {
	return s.st.Tx(ctx, func(tx store.DBTX) error {
		rec, err := s.loadMigrationRecord(ctx, tx)
		if err != nil {
			return err
		}
		if rec == nil || rec.CommittedAt == 0 {
			return ErrMigrationTokenInvalid
		}
		if rec.Switched == nil {
			rec.Switched = map[int64]bool{}
		}
		rec.Switched[id] = true
		return saveMigration(ctx, tx, rec)
	})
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
