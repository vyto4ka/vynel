package subscription

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func clipUTF8(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxBytes {
		return s
	}
	s = s[:maxBytes]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// ServerSummary contains no credentials or raw subscription links.
type ServerSummary struct {
	Name     string `json:"name"`
	Node     string `json:"node"`
	Protocol string `json:"protocol"`
	Network  string `json:"network"`
	Excluded string `json:"excluded,omitempty"` // hidden | xhttp | raw | format
}

type Selection struct {
	Format  Format                `json:"format"`
	Allowed bool                  `json:"allowed"`
	Reason  string                `json:"reason"`
	HWID    service.DeviceVerdict `json:"hwid"`
	Servers []ServerSummary       `json:"servers"`
	Hosts   []service.Host        `json:"-"`
	Headers []HeaderValue         `json:"-"`
}

func deviceHeaders(v service.DeviceVerdict) []HeaderValue {
	var hs []HeaderValue
	if !v.Off {
		hs = append(hs, HeaderValue{Name: "x-hwid-active", Value: "true"})
		if v.NoHWID && !v.OK {
			hs = append(hs, HeaderValue{Name: "x-hwid-not-supported", Value: "true"})
		}
		if v.Full {
			hs = append(hs, HeaderValue{Name: "x-hwid-max-devices-reached", Value: "true"})
		}
	}
	return hs
}

func mayUseLinks(explicit, clientType string) bool {
	_, own := ParseFormat(explicit)
	_, user := ParseFormat(clientType)
	return !own && !user
}

// Inspect uses the same access and filtering decisions as an actual request, but
// reads cached external subscriptions and never registers/touches a device.
func Inspect(ctx context.Context, svc *service.Service, u *store.User, r *http.Request, explicit string, format Format) (Selection, error) {
	return InspectWithDraft(ctx, svc, u, r, explicit, format, nil)
}

// InspectWithDraft behaves like Inspect while optionally applying unsaved «Серверы» edits
// (order, custom names, visibility) before format filtering.
func InspectWithDraft(ctx context.Context, svc *service.Service, u *store.User, r *http.Request, explicit string, format Format, draft []service.SubServerEdit) (Selection, error) {
	return selectHosts(ctx, svc, u, r, format, mayUseLinks(explicit, u.ClientType), false, draft)
}

func selectHosts(ctx context.Context, svc *service.Service, u *store.User, r *http.Request, format Format, mayLink, register bool, draft []service.SubServerEdit) (Selection, error) {
	out := Selection{Format: format, Servers: []ServerSummary{}}
	switch u.Status {
	case store.StatusExpired:
		out.Reason = "Подписка истекла"
		if u.ExpireAt != nil {
			out.Reason += " " + time.Unix(*u.ExpireAt, 0).Format("02.01.2006")
		}
	case store.StatusLimited:
		out.Reason = "Трафик исчерпан"
	case store.StatusDisabled:
		out.Reason = "Подписка отключена"
	}
	if out.Reason != "" {
		return out, nil
	}
	if blocked, count, limit := svc.IPs().Verdict(u.ID, clientIP(r)); blocked {
		out.Reason = fmt.Sprintf("Превышен лимит подключений: %d/%d — отключите лишние устройства", count, limit)
		out.Headers = []HeaderValue{{Name: "x-hwid-max-devices-reached", Value: "true"}}
		return out, nil
	}
	d := service.DeviceInfo{
		HWID:      clipUTF8(r.Header.Get("x-hwid"), 200),
		Platform:  clipUTF8(r.Header.Get("x-device-os"), 200),
		OSVersion: clipUTF8(r.Header.Get("x-ver-os"), 200),
		Model:     clipUTF8(r.Header.Get("x-device-model"), 200),
		UserAgent: clipUTF8(r.UserAgent(), 300),
		IP:        clientIP(r),
	}
	var err error
	if register {
		out.HWID, err = svc.CheckDevice(ctx, u, d)
	} else {
		out.HWID, err = svc.PreviewDevice(ctx, u, d)
	}
	if err != nil {
		return out, err
	}
	out.Headers = deviceHeaders(out.HWID)
	if !out.HWID.OK {
		out.Reason = out.HWID.Reason
		return out, nil
	}
	var hosts []service.Host
	if register {
		hosts, err = svc.SubscriptionHosts(ctx, u, service.RequestDepth(r.Header.Get(service.DepthHeader)))
	} else {
		hosts, err = svc.CurrentHosts(ctx, u)
	}
	if err != nil {
		return out, err
	}
	if len(draft) > 0 {
		hosts = service.ApplySubServerDraft(hosts, draft)
	}
	ua := r.UserAgent()
	oldKaring := karingClient.MatchString(ua) && karingOlderThan(ua, 1, 2, 26)
	isKeqwrt := keqwrtClient.MatchString(ua) && out.Format == FormatBase64
	sbCore := singBoxCore.MatchString(ua) && (out.Format == FormatSingBox || (out.Format == FormatBase64 && mayLink))
	for _, host := range hosts {
		s := ServerSummary{Name: host.Remark, Node: host.NodeCode, Protocol: host.Protocol, Network: host.Network}
		// KeqDroid's mixed payload keeps raw external links next to full Xray configs.
		mixed := mayLink && out.Format == FormatXray && keqClient.MatchString(ua)
		switch {
		case host.Hidden:
			s.Excluded = "hidden"
		case host.Balancer != nil && !out.Format.Supports(host):
			s.Excluded = "balancer"
		case host.Network == "xhttp" && sbCore:
			s.Excluded = "xhttp"
		case host.Network == "xhttp" && oldKaring && karingNeeds1226(host):
			s.Excluded = "xhttp"
		case isKeqwrt && !keqwrtSupportsHost(host):
			if host.Raw != "" {
				s.Excluded = "raw"
			} else {
				s.Excluded = "format"
			}
		case host.Raw != "" && !out.Format.Supports(host) && !mixed:
			s.Excluded = "raw"
		case !out.Format.Supports(host) && !mixed:
			s.Excluded = "format"
		default:
			out.Hosts = append(out.Hosts, host)
		}
		out.Servers = append(out.Servers, s)
	}
	hasVisible := false
	for _, s := range out.Servers {
		if s.Excluded != "hidden" {
			hasVisible = true
			break
		}
	}
	out.Allowed = len(out.Hosts) > 0
	if !out.Allowed {
		if !hasVisible {
			out.Reason = "В подписке нет доступных серверов"
		} else {
			out.Reason = "Нет серверов для этого приложения"
		}
	}
	return out, nil
}

// keqwrtSupportsHost reports whether Lemonochka/keqwrt can import the host as a subscription link
// (VLESS, Hysteria2 / hy2, or WireGuard / AmneziaWG INI).
func keqwrtSupportsHost(h service.Host) bool {
	if h.Raw != "" {
		low := strings.ToLower(strings.TrimSpace(h.Raw))
		return strings.HasPrefix(low, "vless://") ||
			strings.HasPrefix(low, "hysteria2://") ||
			strings.HasPrefix(low, "hy2://") ||
			strings.HasPrefix(low, "hysteria://") ||
			(strings.Contains(h.Raw, "[Interface]") && strings.Contains(h.Raw, "[Peer]"))
	}
	return h.Protocol == "" || h.Protocol == "vless" || h.Protocol == "hysteria"
}
