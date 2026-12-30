package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

// DepthHeader marks a subscription request made by a panel merging another subscription in,
// with how deep in the chain it is. A vynel panel merges its own merged subscriptions in too
// (a subscription in a subscription in a subscription) up to MaxExternalDepth, and then answers
// with its own servers only: two panels that include each other stop after a few rounds, and
// the servers that come back twice are listed once.
const DepthHeader = "X-Vynel-Depth"

// MaxExternalDepth is how many levels of merged subscriptions a subscription goes down.
const MaxExternalDepth = 3

// ExternalRefreshEvery is how often external subscriptions are fetched again in the background;
// a failed fetch is retried sooner. A subscription request also fetches the merged ones that are
// older than externalOnRequest (at most externalOnRequestWait), so a friend's new server shows up
// on the next update. Users always get the last good copy.
const (
	ExternalRefreshEvery  = 30 * time.Minute
	externalRetry         = 5 * time.Minute
	externalOnRequest     = time.Minute
	externalOnRequestWait = 6 * time.Second
	externalMaxBody       = 2 << 20
)

// DefaultExternalUserAgent is what the panel poses as when an external subscription has no
// User-Agent of its own: an app every panel answers with links.
const DefaultExternalUserAgent = "v2rayNG/1.10.0"

// RequestDepth reads the depth of a subscription request (0 = an app, not a panel).
func RequestDepth(header string) int {
	n, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// externalClient fetches external subscriptions (tests replace it). Like siteClient it reaches
// public addresses only: the address of a subscription is typed in by an admin, and the panel
// must not be a way to probe the server's own network (127.0.0.1, the cloud metadata service).
var externalClient = &http.Client{
	Timeout: 15 * time.Second,
	Transport: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 6 * time.Second, Control: publicOnly}).DialContext,
		TLSHandshakeTimeout:   6 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
	},
}

// RefreshExternalSub fetches an external subscription now and stores its servers (on failure
// the last good copy stays and the error is shown in the panel).
func (s *Service) RefreshExternalSub(ctx context.Context, id int64) error {
	return s.refreshExternal(ctx, id, 1)
}

// refreshExternal fetches one external subscription, asking another panel for depth (merged
// subscriptions only affect subscriptions, not nodes: no reconcile).
func (s *Service) refreshExternal(ctx context.Context, id int64, depth int) error {
	e, err := store.BeginExternalFetch(ctx, s.st.DB, id)
	if err != nil {
		return err
	}
	links, ferr := s.fetchExternal(ctx, e.URL, e.FetchIdentity, depth)
	msg := ""
	if ferr != nil {
		msg = ferr.Error()
	}
	applied, err := store.SetExternalFetch(ctx, s.st.DB, e, links, msg)
	if err != nil || !applied {
		return err
	}
	s.Invalidate()
	return ferr
}

// freshenExternals fetches the user's merged subscriptions whose copy is older than a minute,
// all at once and for a few seconds at most; a fetch already running for another request is
// waited for, not repeated. It reports whether any copy changed.
func (s *Service) freshenExternals(ctx context.Context, snap *configSnapshot, u *store.User, groups []int64, depth int) bool {
	now := s.now()
	var waits []chan struct{}
	for _, g := range s.grantsOf(snap, u.ID, groups) {
		due, ok := snap.externalDue[g.RefID]
		if g.Kind != store.GrantExternal || !g.Active || !ok || now.Before(due) {
			continue
		}
		s.freshenMu.Lock()
		if s.freshenOn == nil {
			s.freshenOn = map[int64]chan struct{}{}
		}
		done, running := s.freshenOn[g.RefID]
		if !running {
			done = make(chan struct{})
			s.freshenOn[g.RefID] = done
			go func(id int64, done chan struct{}) {
				defer func() {
					s.freshenMu.Lock()
					delete(s.freshenOn, id)
					s.freshenMu.Unlock()
					close(done)
				}()
				fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), externalOnRequestWait)
				defer cancel()
				_ = s.refreshExternal(fctx, id, depth+1)
			}(g.RefID, done)
		}
		s.freshenMu.Unlock()
		waits = append(waits, done)
	}
	timeout := time.After(externalOnRequestWait)
	for _, d := range waits {
		select {
		case <-d:
		case <-timeout:
			return true
		case <-ctx.Done():
			return true
		}
	}
	return len(waits) > 0
}

// refreshDueExternals fetches the external subscriptions whose copy is old (in the background:
// a slow site must not hold up maintenance).
func (s *Service) refreshDueExternals(ctx context.Context) {
	if !s.externalBusy.TryLock() {
		return
	}
	subs, err := store.ListExternalSubs(ctx, s.st.DB)
	if err != nil {
		s.externalBusy.Unlock()
		return
	}
	now := s.now()
	var due []int64
	for _, e := range subs {
		if !e.Enabled {
			continue
		}
		if !now.Before(externalFetchDue(e, ExternalRefreshEvery)) {
			due = append(due, e.ID)
		}
	}
	if len(due) == 0 {
		s.externalBusy.Unlock()
		return
	}
	go func() {
		defer s.externalBusy.Unlock()
		for _, id := range due {
			if ctx.Err() != nil {
				return
			}
			fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			_ = s.RefreshExternalSub(fctx, id)
			cancel()
		}
	}()
}

func externalFetchDue(e *store.ExternalSub, interval time.Duration) time.Time {
	if e.Error != "" || e.FetchedAt == nil && e.AttemptedAt != nil {
		at := e.CreatedAt
		if e.AttemptedAt != nil {
			at = *e.AttemptedAt
		} else if e.FetchedAt != nil {
			at = *e.FetchedAt
		}
		return time.Unix(at, 0).Add(externalRetry)
	}
	if e.FetchedAt != nil {
		return time.Unix(*e.FetchedAt, 0).Add(interval)
	}
	return time.Time{}
}

// fetchExternal returns the links of a subscription, one per line. Server links given instead of
// a subscription are the links themselves. A link to a subscription of this panel is read
// directly (no HTTP, and its own merged subscriptions come along). who is the app and device the
// panel poses as; empty fields keep the defaults.
func (s *Service) fetchExternal(ctx context.Context, raw string, who store.FetchIdentity, depth int) (string, error) {
	if !isSubscriptionURL(raw) {
		return strings.Join(linkLines([]byte(raw)), "\n"), nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("not a link")
	}
	if user := s.ownSubscriptionUser(ctx, u); user != nil {
		hosts, err := s.SubscriptionHosts(ctx, user, depth)
		if err != nil {
			return "", err
		}
		var visible []Host
		for _, h := range hosts {
			if !h.Hidden {
				visible = append(visible, h)
			}
		}
		if s.SubFirstUsernameEnabled(ctx) {
			visible = WithFirstConfigUsername(visible, user.Username)
		}
		var lines []string
		for _, h := range visible {
			// A server with a key of its own (a cascade, one merged in from elsewhere)
			// keeps it; the user's key is for the rest.
			id := h.UUID
			if id == "" {
				id = user.UUID
			}
			lines = append(lines, HostLink(h, id))
		}
		if user.Status != store.StatusActive || len(lines) == 0 {
			return "", fmt.Errorf("the subscription of %s on this panel has no servers (%s)", user.Username, user.Status)
		}
		return strings.Join(lines, "\n"), nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", err
	}
	// Ask as a regular app (v2rayNG unless the admin chose another) with a steady device id.
	sum := sha256.Sum256([]byte("vynel-external|" + raw))
	ua := cmp.Or(who.UserAgent, DefaultExternalUserAgent)
	req.Header.Set("User-Agent", ua)
	req.Header.Set("x-hwid", cmp.Or(who.HWID, hex.EncodeToString(sum[:8])))
	req.Header.Set("x-device-os", cmp.Or(who.DeviceOS, "Linux"))
	req.Header.Set("x-device-model", cmp.Or(who.DeviceModel, "vynel"))
	if who.OSVersion != "" {
		req.Header.Set("x-ver-os", who.OSVersion)
	}
	req.Header.Set(DepthHeader, strconv.Itoa(depth))
	resp, err := externalClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, externalMaxBody))
	if err != nil {
		return "", err
	}
	lines := linkLines(body)
	if len(lines) == 0 {
		return "", fmt.Errorf("no server links in the answer to %s (only links in base64 or plain text are understood; this app may get another format, try another User-Agent)", ua)
	}
	return strings.Join(lines, "\n"), nil
}

// ownSubscriptionUser is the user whose subscription a link of this panel is (nil = not ours).
func (s *Service) ownSubscriptionUser(ctx context.Context, u *url.URL) *store.User {
	domain, _ := s.Setting(ctx, SettingSubDomain, "")
	if domain == "" || !strings.EqualFold(u.Hostname(), domain) {
		return nil
	}
	token, ok := strings.CutPrefix(u.Path, s.SubPrefix(ctx))
	if !ok {
		return nil
	}
	token, _, _ = strings.Cut(token, "/")
	user, err := store.GetUserBySubToken(ctx, s.st.DB, token)
	if err != nil {
		return nil
	}
	return user
}

// linkLines finds the server links in a subscription body: base64 (any flavour) or plain text.
func linkLines(body []byte) []string {
	text := strings.TrimSpace(string(body))
	if !strings.Contains(text, "://") {
		compact := strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' || r == ' ' {
				return -1
			}
			return r
		}, text)
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			if b, err := enc.DecodeString(compact); err == nil && strings.Contains(string(b), "://") {
				text = string(b)
				break
			}
		}
	}
	var out []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		// A provider's routing profile is metadata, not a server. Merging it would
		// override this panel's routing in clients that understand routing links.
		if routingMetadata(l) {
			continue
		}
		if i := strings.Index(l, "://"); i > 0 && !strings.HasPrefix(l, "http") && !strings.ContainsAny(l[:i], " \t") {
			out = append(out, l)
		}
	}
	return out
}

func routingMetadata(link string) bool {
	u, err := url.Parse(link)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, "routing") || strings.EqualFold(u.Host, "autorouting")
}

// ParseLinks turns stored links into hosts. VLESS (raw/xhttp) and Hysteria2 links become full
// hosts every format can carry; other links go on as they are, in the links format only.
func ParseLinks(text string) []Host {
	var out []Host
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || routingMetadata(l) {
			continue
		}
		if h, ok := parseLink(l); ok {
			out = append(out, h)
			continue
		}
		remark := l
		if i := strings.LastIndex(l, "#"); i >= 0 {
			if r, err := url.PathUnescape(l[i+1:]); err == nil {
				remark = r
			}
		}
		out = append(out, Host{Raw: l, Remark: remark, Protocol: "raw"})
	}
	return out
}

func parseLink(l string) (Host, bool) {
	u, err := url.Parse(l)
	if err != nil || u.User == nil || u.Hostname() == "" {
		return Host{}, false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 || port > 65535 {
		return Host{}, false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || hasDuplicateQueryKey(q) {
		return Host{}, false
	}
	if _, ok := u.User.Password(); ok {
		return Host{}, false
	}
	if hasUnsupportedLinkOption(q, u.Scheme) {
		return Host{}, false
	}
	h := Host{Remark: u.Fragment, Address: u.Hostname(), Port: port, UUID: u.User.Username(), SNI: q.Get("sni")}
	if a := q.Get("alpn"); a != "" {
		h.ALPN = strings.Split(a, ",")
	}
	switch u.Scheme {
	case "hysteria2", "hy2":
		h.Protocol, h.Network, h.Security = "hysteria", "hysteria", "tls"
		if h.SNI == "" && net.ParseIP(h.Address) == nil {
			h.SNI = h.Address
		}
		return h, true
	case "vless":
		h.Protocol, h.Security, h.Flow, h.Fingerprint = "vless", q.Get("security"), q.Get("flow"), q.Get("fp")
		if h.Security == "" {
			h.Security = "none"
		}
		if e := q.Get("encryption"); e != "" && e != "none" {
			return Host{}, false
		}
		switch q.Get("type") {
		case "", "tcp", "raw":
			h.Network = "tcp"
			if q.Get("headerType") != "" && q.Get("headerType") != "none" {
				return Host{}, false
			}
		case "xhttp":
			h.Network, h.Path, h.HostHeader, h.Mode = "xhttp", q.Get("path"), q.Get("host"), q.Get("mode")
			if x := q.Get("extra"); x != "" {
				if json.Unmarshal([]byte(x), &h.Extra) != nil || h.Extra == nil || !ExternalXHTTPDownloadSupported(h.Extra) {
					return Host{}, false
				}
			}
			syncXHTTPMode(&h, false)
			h.Mihomo = true
		default:
			return Host{}, false // ws, grpc…: passed on as links
		}
		switch h.Security {
		case "reality":
			h.PublicKey, h.ShortID, h.PQV, h.SpiderX = q.Get("pbk"), q.Get("sid"), q.Get("pqv"), q.Get("spx")
			h.MLKEM = true
			if h.PublicKey == "" {
				return Host{}, false
			}
		case "tls":
		case "none":
		default:
			return Host{}, false
		}
		return h, true
	}
	return Host{}, false
}

func hasDuplicateQueryKey(q url.Values) bool {
	for _, values := range q {
		if len(values) != 1 {
			return true
		}
	}
	return false
}

func hasUnsupportedLinkOption(q url.Values, scheme string) bool {
	for key, values := range q {
		val := values[0]
		switch strings.ToLower(key) {
		case "insecure", "allowinsecure", "allow_insecure", "skip-cert-verify":
			if val != "" && val != "0" && !strings.EqualFold(val, "false") {
				return true // keep a verification override only in the original link
			}
		case "fm", "finalmask", "pcs", "pinsha256", "pinnedpeercertsha256",
			"vcn", "verifypeercertbyname", "ech", "echconfiglist", "mldsa65verify",
			"disable_sni", "mport", "ports":
			if val != "" {
				return true
			}
		case "obfs", "obfs-password":
			if (scheme == "hysteria2" || scheme == "hy2") && val != "" {
				return true
			}
		}
	}
	return false
}

// ExternalXHTTPDownloadSupported reports whether structured clients can preserve the
// download connection's verification options.
func ExternalXHTTPDownloadSupported(extra map[string]any) bool {
	raw, exists := extra["downloadSettings"]
	if !exists {
		return true
	}
	download, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	for _, field := range []string{"finalmask", "mldsa65Verify", "pinnedPeerCertSha256", "verifyPeerCertByName", "echConfigList"} {
		if _, ok := download[field]; ok {
			return false
		}
	}
	for _, field := range []string{"tlsSettings", "realitySettings"} {
		if raw, present := download[field]; present {
			settings, ok := raw.(map[string]any)
			if !ok {
				return false
			}
			for key := range settings {
				switch key {
				case "serverName", "fingerprint", "alpn":
				case "publicKey", "shortId":
					if field != "realitySettings" {
						return false
					}
				default:
					return false
				}
			}
		}
	}
	return true
}

// SubscriptionHosts is everything a user's subscription lists: the own servers, then cascades
// and servers from merged subscriptions, each server once. depth is how deep in a chain of
// merged subscriptions the request is (0 = an app): below MaxExternalDepth the merged ones come
// along, refreshed first when their copy is old.
func (s *Service) SubscriptionHosts(ctx context.Context, u *store.User, depth int) ([]Host, error) {
	return s.subscriptionHosts(ctx, u, depth, true)
}

// CurrentHosts is what the subscription lists now, from the copies at hand (for the panel's own
// views: they do not fetch anything).
func (s *Service) CurrentHosts(ctx context.Context, u *store.User) ([]Host, error) {
	return s.subscriptionHosts(ctx, u, 0, false)
}

func (s *Service) subscriptionHosts(ctx context.Context, u *store.User, depth int, freshen bool) ([]Host, error) {
	groups, err := store.UserGroupIDs(ctx, s.st.DB, u.ID)
	if err != nil {
		return nil, err
	}
	snap, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	withExternal := depth < MaxExternalDepth
	if withExternal && freshen && s.freshenExternals(ctx, snap, u, groups, depth) {
		if snap, err = s.snapshot(ctx); err != nil {
			return nil, err
		}
	}
	own := snap.userHosts(u.ID, groups, s.now().Unix())
	all := append(own, s.extraHosts(snap, u, groups, own, withExternal)...)
	return sortSubscriptionHosts(all, snap.serverOrder), nil
}
