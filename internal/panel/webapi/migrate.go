package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/migratetoken"
	"github.com/vyto4ka/vynel/internal/panel/backup"
	"github.com/vyto4ka/vynel/internal/panel/service"
)

func (s *Server) migrateCreateToken(r *http.Request) (any, error) {
	ctx := r.Context()
	var in struct {
		KeepRemoteNodes *bool  `json:"keepRemoteNodes"`
		IncludeCerts    *bool  `json:"includeCerts"`
		URL             string `json:"url"`
		IP              string `json:"ip"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			return nil, err
		}
	}
	keepNodes := true
	if in.KeepRemoteNodes != nil {
		keepNodes = *in.KeepRemoteNodes
	}
	includeCerts := true
	if in.IncludeCerts != nil {
		includeCerts = *in.IncludeCerts
	}

	baseURL := strings.TrimSpace(in.URL)
	if baseURL == "" {
		var err error
		baseURL, err = s.svc.MigrationPanelURL(ctx)
		if err != nil {
			return nil, err
		}
	} else {
		u, err := url.Parse(baseURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return nil, badRequest("неверный URL панели (ожидается https://домен[:порт]/путь/)")
		}
		if u.Path == "" || u.Path == "/" {
			if p, perr := s.svc.WebPath(ctx); perr == nil && p != "" {
				u.Path = p
				baseURL = u.String()
			}
		}
	}
	if baseURL == "" {
		return nil, badRequest("не задан домен панели: укажите URL вручную или настройте домен")
	}

	fallbackIP := strings.TrimSpace(in.IP)
	if fallbackIP != "" {
		if net.ParseIP(fallbackIP) == nil {
			return nil, badRequest("неверный IP-адрес источника")
		}
	} else {
		fallbackIP = s.svc.PanelFallbackIP(ctx)
	}

	var certFP string
	if u, err := url.Parse(baseURL); err == nil && u.Scheme == "https" {
		certFP = service.PanelCertFingerprint(s.cfg.DataDir, u.Hostname())
	}

	secret, st, err := s.svc.CreateMigrationToken(ctx, actor(r), service.MigrationTokenInput{
		KeepRemoteNodes: keepNodes,
		IncludeCerts:    includeCerts,
	})
	if err != nil {
		return nil, err
	}
	tok := migratetoken.Token{
		URL:        baseURL,
		IP:         fallbackIP,
		CertSHA256: certFP,
		Secret:     secret,
	}
	return map[string]any{
		"token":  tok.Encode(),
		"status": st,
		"url":    baseURL,
		"ip":     fallbackIP,
	}, nil
}

func (s *Server) migrateRevokeToken(r *http.Request) (any, error) {
	if err := s.svc.RevokeMigrationToken(r.Context(), actor(r)); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func bearerSecret(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) < 7 || !strings.EqualFold(auth[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(auth[7:])
}

func (s *Server) pauseMigrationBot(ctx context.Context) error {
	if s.cfg.Bot == nil || s.svc.BotToken(ctx) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s.cfg.Bot.SyncNow()
	for !s.cfg.Bot.Status().Paused {
		select {
		case <-ctx.Done():
			return &httpError{http.StatusServiceUnavailable, "source bot has not stopped"}
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

func (s *Server) preparePull(ctx context.Context, secret string) (*os.File, *backup.Meta, error) {
	s.migrateMu.Lock()
	defer s.migrateMu.Unlock()
	st, err := s.svc.VerifyMigrationPull(ctx, secret)
	if err != nil {
		return nil, nil, err
	}
	var tmp *os.File
	ready := false
	defer func() {
		if ready {
			return
		}
		if tmp != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if err := s.svc.AbortMigrationPull(rollback, st.Snapshot); err != nil {
			s.log.Error("cannot roll back migration pull", "err", err)
		}
		if s.cfg.Bot != nil {
			s.cfg.Bot.SyncNow()
		}
	}()
	if err := s.pauseMigrationBot(ctx); err != nil {
		return nil, nil, err
	}
	tmp, err = os.CreateTemp(s.cfg.DataDir, ".vynel-migrate-pull-*")
	if err != nil {
		return nil, nil, err
	}
	meta, err := backup.CreateWithOptions(ctx, s.svc.Store(), s.cfg.DataDir, s.cfg.Version, tmp, backup.CreateOptions{
		Migration: true, KeepRemoteNodes: st.KeepRemoteNodes, IncludeCerts: st.IncludeCerts, PauseBot: true,
	})
	if err != nil {
		return nil, nil, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return nil, nil, err
	}
	ready = true
	return tmp, meta, nil
}

func (s *Server) migratePull(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(backup.MigrateHeader, backup.HandoffVersion)
	if r.Header.Get(backup.MigrateHeader) != backup.HandoffVersion {
		writeError(w, r, &httpError{http.StatusUpgradeRequired, "update the receiving panel before migration"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	done, err := s.guard.beginFast(clientIP(r))
	if err != nil {
		writeLoginError(w, r, err)
		return
	}
	secret := bearerSecret(r)
	tmp, meta, err := s.preparePull(r.Context(), secret)
	if err != nil {
		done(false)
		if errors.Is(err, service.ErrMigrationTokenInvalid) {
			time.Sleep(loginFailDelay)
			s.log.Warn("panel migration pull rejected", "ip", clientIP(r))
			writeError(w, r, &httpError{http.StatusUnauthorized, "токен переезда недействителен, просрочен или уже использован"})
			return
		}
		var he *httpError
		if !errors.As(err, &he) {
			he = &httpError{http.StatusInternalServerError, err.Error()}
		}
		writeError(w, r, he)
		return
	}
	done(true)
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	fi, err := tmp.Stat()
	if err != nil {
		writeError(w, r, &httpError{http.StatusInternalServerError, err.Error()})
		return
	}

	// Lift the default 60s WriteTimeout for potentially large backup archives.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
	name := filepath.Base(backup.FileName(meta, s.svc.BotLocation(r.Context())))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, tmp); err != nil {
		s.log.Warn("panel migration pull stream interrupted", "ip", clientIP(r), "err", err)
		return
	}
	s.log.Info("panel migration snapshot pulled", "ip", clientIP(r), "bytes", fi.Size(),
		"keep_remote_nodes", meta.KeepRemoteNodes, "has_certs", meta.HasCerts)
}

func (s *Server) migrateCommit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(backup.MigrateHeader, backup.HandoffVersion)
	if r.Header.Get(backup.MigrateHeader) != backup.HandoffVersion {
		writeError(w, r, &httpError{http.StatusUpgradeRequired, "update the receiving panel before migration"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	done, err := s.guard.beginFast(clientIP(r))
	if err != nil {
		writeLoginError(w, r, err)
		return
	}
	var in service.MigrationTarget
	if r.ContentLength != 0 {
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&in); err != nil {
			done(false)
			writeError(w, r, &httpError{http.StatusBadRequest, "bad json"})
			return
		}
	}
	secret := bearerSecret(r)
	if in.GatewayAddr != "" && validRemoteGatewayAddr(in.GatewayAddr) == "" {
		done(false)
		writeError(w, r, &httpError{http.StatusBadRequest, "invalid gateway address"})
		return
	}
	s.migrateMu.Lock()
	outcome, err := s.svc.CommitMigration(r.Context(), secret, in)
	if err != nil {
		s.migrateMu.Unlock()
		done(false)
		if errors.Is(err, service.ErrMigrationTokenInvalid) {
			time.Sleep(loginFailDelay)
			s.log.Warn("panel migration commit rejected", "ip", clientIP(r))
			writeError(w, r, &httpError{http.StatusUnauthorized, "токен переезда недействителен, просрочен или уже использован"})
			return
		}
		writeError(w, r, &httpError{http.StatusInternalServerError, err.Error()})
		return
	}
	defer s.migrateMu.Unlock()
	done(true)
	ctx := context.WithoutCancel(r.Context())
	if outcome.BotPaused {
		if err := s.pauseMigrationBot(ctx); err != nil {
			writeError(w, r, &httpError{http.StatusServiceUnavailable, "source bot has not stopped, retry commit"})
			return
		}
	}
	var nodesSwitched int
	var nodesFailed []string
	gwAddr := validRemoteGatewayAddr(in.GatewayAddr)
	if outcome.KeepRemoteNodes && gwAddr != "" && s.cfg.SwitchNodes != nil {
		switchCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		nodesSwitched, nodesFailed = s.cfg.SwitchNodes(switchCtx, gwAddr)
	}
	s.log.Info("panel migration committed", "ip", clientIP(r), "new_ip", in.NewIP, "gateway_addr", gwAddr,
		"bot_paused", outcome.BotPaused, "nodes_switched", nodesSwitched, "nodes_failed", len(nodesFailed))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":            true,
		"recipient":     in.Recipient,
		"snapshot":      in.Snapshot,
		"botPaused":     outcome.BotPaused,
		"nodesSwitched": nodesSwitched,
		"nodesFailed":   nodesFailed,
	})
}

func validRemoteGatewayAddr(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	host, portStr, err := net.SplitHostPort(raw)
	if err != nil || strings.TrimSpace(host) == "" {
		return ""
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return ""
	}
	if strings.EqualFold(host, "localhost") {
		return ""
	}
	return net.JoinHostPort(host, portStr)
}
