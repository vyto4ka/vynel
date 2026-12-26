// Package service holds the panel's business logic. Every transport (CLI, web, bot, future API)
// calls these methods; they never touch the store directly (docs/ARCHITECTURE.md §4.1, §12).
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vyto4ka/vynel/internal/certs"
	"github.com/vyto4ka/vynel/internal/geostore"
	"github.com/vyto4ka/vynel/internal/i18n"
	"github.com/vyto4ka/vynel/internal/node/inventory"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/vycheck"
	"github.com/vyto4ka/vynel/internal/warp"
)

// ErrInvalid marks input validation failures.
var ErrInvalid = errors.New("invalid input")

// invalidError is an input error that keeps its format and arguments, so the web interface can
// say it in the admin's language (internal/i18n); Error() is the Russian text, as before.
type invalidError struct {
	format string
	args   []any
}

func invalid(format string, args ...any) error { return &invalidError{format, args} }

func (e *invalidError) Is(target error) bool { return target == ErrInvalid }

func (e *invalidError) text() string {
	args := make([]any, len(e.args))
	for i, a := range e.args {
		if ie, ok := a.(*invalidError); ok {
			a = ie.text()
		}
		args[i] = a
	}
	return fmt.Sprintf(e.format, args...)
}

func (e *invalidError) Error() string { return ErrInvalid.Error() + ": " + e.text() }

// Localize is the message without the "invalid input" prefix, in lang.
func (e *invalidError) Localize(lang string) string { return i18n.Sprintf(lang, e.format, e.args...) }

// InField says where an input error is, as the panel names it ("«Маршруты»", "«Всегда
// напрямую», строка 3"): the admin sees which field and line to fix. Other errors pass as they are.
func InField(where string, err error) error {
	if err == nil || !errors.Is(err, ErrInvalid) {
		return err
	}
	var inner *invalidError
	if !errors.As(err, &inner) {
		return invalid("%s: %s", where, strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "))
	}
	msg := inner.text()
	if strings.HasPrefix(msg, "«") || strings.HasPrefix(msg, "строка ") {
		return invalid("%s, %s", where, inner) // the message starts with a place inside this one
	}
	return invalid("%s: %s", where, inner)
}

// Re-exported store errors so transports do not import store.
var (
	ErrNotFound = store.ErrNotFound
	ErrConflict = store.ErrConflict
)

// Actor identifies who performs an action (audit log).
type Actor struct {
	Kind string // admin|bot|cli|system|api
	ID   string
}

// Common actors.
var (
	ActorSystem = Actor{Kind: "system"}
	ActorCLI    = Actor{Kind: "cli"}
)

// Event types written to the outbox.
const (
	EvNodeChanged    = "node.changed"
	EvNodeDeleted    = "node.deleted"
	EvProfileChanged = "profile.changed"
	EvInboundChanged = "inbound.changed"
	EvGroupChanged   = "group.changed"
	EvUserChanged    = "user.changed"
	EvUserDeleted    = "user.deleted"
	EvSettingChanged = "setting.changed"
)

// Service is the entry point to the business logic.
type Service struct {
	st        *store.Store
	now       func() time.Time
	startedAt time.Time
	tpl       templateCache
	// OnChange is called after every committed change (the reconciler hooks in here for instant pushes).
	OnChange func()

	noticeOnce     sync.Once
	notices        chan Notice
	ipOnce         sync.Once
	ips            *IPTracker
	ipLog          ipLog // addresses written for the «Аналитика» page
	bindMu         sync.Mutex
	bindFor        string                // the bind code global distinct-ID tries are counted for
	bindDistinct   map[int64]bool        // distinct Telegram IDs that failed on bindFor
	bindByID       map[int64]*bindClient // per-Telegram-ID failures and 1/s throttle
	tgUsedMu       sync.Mutex
	tgUsed         map[string]int64 // sha256(initData) -> unix expiry (prevents Mini App replay)
	grantCheck     int64            // when Maintenance last looked for ended grants
	cache          confCache
	snapMu         sync.Mutex // one snapshot builder at a time
	freshenMu      sync.Mutex
	freshenOn      map[int64]chan struct{} // external id -> done, while a fetch runs
	externalBusy   sync.Mutex
	geoRefreshBusy sync.Mutex
	geoWriteMu     sync.RWMutex
	deliveryMu     sync.RWMutex
	api            apiState // public API: token touches, webhook dispatcher
	// NodeConnected says whether a node has a live session; the API tells when that changes.
	NodeConnected func(int64) bool
	// SelfCertStatus reads the certificate of a panel domain (app.go wires the panel's nginx
	// certificate manager in here); nil = certificates are managed elsewhere (Caddy).
	SelfCertStatus func(domain string) (certs.Status, bool)
	// SelfCertRenew force-renews certificates of the panel's own nginx (empty domain = all).
	SelfCertRenew func(ctx context.Context, domain string) ([]string, error)
	// Geo manages panel .dat geo assets (geosite/geoip) and their in-memory index.
	Geo *geostore.Store
	// WarpProvision registers a Cloudflare WARP account (or binds WARP+) from a connected node.
	WarpProvision func(ctx context.Context, nodeID int64, transport, licenseKey string, existing *warp.Credentials) (*warp.Credentials, error)
	// WarpCheck runs a live cdn-cgi/trace check through a node's WARP tunnel.
	WarpCheck func(ctx context.Context, nodeID int64, req warp.CheckRequest) (*warp.CheckResult, error)
	// NodeInventoryFetch collects a fresh host inventory snapshot from a connected node.
	NodeInventoryFetch func(ctx context.Context, nodeID int64) (*inventory.Snapshot, error)
	// NodeVycheckStart asks a connected node agent to run vycheck in the background.
	NodeVycheckStart func(ctx context.Context, nodeID int64, req vycheck.Request) error
	// NodeVycheckCancel asks a connected node agent to stop an active vycheck run.
	NodeVycheckCancel func(ctx context.Context, nodeID int64, runID string) error
	// LocalVycheck runs vycheck directly for a local node when no in-process agent session is connected.
	LocalVycheck *vycheck.Runner
	// PortProbe checks whether a host TCP port is free to bind; nil uses live net.Listen + ss.
	PortProbe          PortProbe
	portMu             sync.Mutex
	ReserveListener    func(key, addr string) (release func(), err error)
	SyncListeners      func(context.Context) error
	BoundListenerAddr  func(string) string
	ProxyOnLocalNode   bool
	proxyRebindPending atomic.Bool

	vycheck vycheckState
}

// New creates a service over a store.
func New(st *store.Store) *Service {
	return &Service{st: st, now: time.Now, startedAt: time.Now()}
}

// Store exposes the underlying store for read-heavy components (reconciler, gateway).
func (s *Service) Store() *store.Store { return s.st }

// SetClock replaces the clock (tests).
func (s *Service) SetClock(now func() time.Time) {
	s.now = now
	s.startedAt = now()
	store.Now = now
}

// Now returns the service clock.
func (s *Service) Now() time.Time {
	return s.now()
}

// change runs fn in a transaction, then records the audit entry and the outbox event in the same
// transaction, and finally notifies OnChange.
type change struct {
	actor    Actor
	action   string // audit action, e.g. user.create
	entity   string
	entityID func() int64
	event    string
	diff     any
}

func (s *Service) mutate(ctx context.Context, c change, fn func(q store.DBTX) error) error {
	write := func(q store.DBTX) error { return writeChange(ctx, q, c, fn) }
	if q, ok := s.st.DB.Transaction(ctx); ok {
		return write(q)
	}
	if err := s.syncTemplates(ctx); err != nil {
		return err
	}
	if err := s.st.Tx(ctx, write); err != nil {
		return err
	}
	s.changed()
	return nil
}

func writeChange(ctx context.Context, q store.DBTX, c change, fn func(q store.DBTX) error) error {
	if err := fn(q); err != nil {
		return err
	}
	var id int64
	if c.entityID != nil {
		id = c.entityID()
	}
	diff := "{}"
	if c.diff != nil {
		b, err := json.Marshal(c.diff)
		if err != nil {
			return err
		}
		diff = string(b)
	}
	if err := store.AddAudit(ctx, q, store.AuditEntry{
		Actor: c.actor.Kind, ActorID: c.actor.ID, Action: c.action, Entity: c.entity, EntityID: id, Diff: diff,
	}); err != nil {
		return err
	}
	if c.event != "" {
		return store.AddEvent(ctx, q, c.event, id, nil)
	}
	return nil
}

func (s *Service) changed() {
	s.Invalidate()
	if s.OnChange != nil {
		s.OnChange()
	}
}

func idOf(p *int64) func() int64 { return func() int64 { return *p } }

// Settings keys.
const (
	SettingXrayAPIPort   = "node.xray_api_port" // Xray API port on every node (127.0.0.1)
	SettingGatewayAddr   = "gateway.addr"       // host:port nodes dial (goes into join tokens)
	SettingGatewayListen = "gateway.listen"     // local address from --gateway-listen
	SettingGatewaySNI    = "gateway.sni"        // required TLS server name of the gateway
)

// Setting returns a setting or its default.
func (s *Service) Setting(ctx context.Context, key, def string) (string, error) {
	if overrides, ok := ctx.Value(listenerSettings{}).(map[string]string); ok {
		if v, ok := overrides[key]; ok {
			return v, nil
		}
	}
	if settings, ok := ctx.Value(proxySettings{}).(map[string]string); ok {
		if v, ok := settings[key]; ok {
			return v, nil
		}
		return def, nil
	}
	// CLI changes must reach both cookie creation and verification immediately.
	if key == SettingWebLogin || key == settingWebPassword || key == settingWebSessionKy {
		return s.settingFresh(ctx, key, def)
	}
	m, err := s.settingsMap(ctx)
	if err != nil {
		return def, err
	}
	if v, ok := m[key]; ok {
		return v, nil
	}
	return def, nil
}

// settingFresh reads one setting directly from SQLite, bypassing the in-memory settings cache so
// updates made by another process (such as `vynel admin bot code` or `bot token`) take effect at once.
func (s *Service) settingFresh(ctx context.Context, key, def string) (string, error) {
	v, ok, err := store.GetSetting(ctx, s.st.DB, key)
	if err != nil {
		return def, err
	}
	if !ok {
		return def, nil
	}
	return v, nil
}

// SetSetting stores a setting, redacting secret keys in the audit log.
func (s *Service) SetSetting(ctx context.Context, actor Actor, key, value string) error {
	listenerChange := false
	switch key {
	case SettingSubPort, SettingWebPort, SettingSubAddress, SettingWebAddress, SettingSubListen, SettingWebListen:
		listenerChange = true
		s.portMu.Lock()
		defer s.portMu.Unlock()
	}
	if key == SettingSubPort || key == SettingWebPort {
		value = strings.TrimSpace(value)
	}
	shown := value
	if IsSecretSetting(key) && value != "" {
		shown = "***"
	}
	var nextListeners context.Context
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	err := s.mutate(ctx, change{actor: actor, action: "setting.set", entity: "setting", event: EvSettingChanged, diff: map[string]string{key: shown}}, func(q store.DBTX) error {
		if key == settingMigrateToken {
			if paused, err := store.WritesPaused(ctx, q); err != nil {
				return err
			} else if paused {
				return invalid("переезд уже начат")
			}
		}
		if listenerChange {
			// Check and persist against one SQLite write transaction, including other CLI writers.
			settings, err := store.AllSettings(ctx, q)
			if err != nil {
				return err
			}
			current := context.WithValue(ctx, proxySettings{}, settings)
			values := map[string]string{key: value}
			next := context.WithValue(current, listenerSettings{}, values)
			if key == SettingSubPort || key == SettingSubAddress {
				if err := s.validatePublicPortSetting(next, SettingSubPort); err != nil {
					return err
				}
			}
			if key == SettingWebPort || key == SettingWebAddress || key == SettingSubPort || key == SettingSubAddress {
				if err := s.validatePublicPortSetting(next, SettingWebPort); err != nil {
					return err
				}
			}
			if (key == SettingSubListen || key == SettingWebListen) && strings.TrimSpace(value) != "" {
				if _, port := splitListenPort(value); port == 0 {
					return invalid("ожидается внутренний адрес с числовым портом от 1 до 65535")
				}
			}
			release, err = s.reserveUpstreams(current, values, true)
			if err != nil {
				return err
			}
			if _, inTx := s.st.DB.Transaction(ctx); s.SyncListeners != nil && !inTx {
				nextListeners = next
			}
		}
		return store.SetSetting(ctx, q, key, value)
	})
	if err != nil || nextListeners == nil {
		return err
	}
	_, err = s.syncUpstreams(nextListeners)
	return err
}
