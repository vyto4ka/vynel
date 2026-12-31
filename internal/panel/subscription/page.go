package subscription

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/vyto4ka/vynel/internal/i18n"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

// PageScript is the client script served as a same-origin JS asset so strict proxy CSP
// (default-src 'self' without 'unsafe-inline') allows copy buttons, OS tabs and device actions.
//
//go:embed page.js
var PageScript []byte

var osDisplayNames = map[string]string{
	"ios":     "iOS",
	"android": "Android",
	"windows": "Windows",
	"macos":   "macOS",
	"linux":   "Linux",
}

const defaultKeqDroidNoteRU = "Рекомендуем: маршруты, HWID, объявления"
const defaultKeqDroidNoteEN = "Recommended: routing, HWID, announcements"

// DetectClientOS inspects Sec-CH-UA-Platform and User-Agent to pick "ios", "android",
// "windows", "macos" or "linux" ("" when unknown).
func DetectClientOS(r *http.Request) string {
	if r == nil {
		return ""
	}
	ch := strings.ToLower(strings.Trim(r.Header.Get("Sec-CH-UA-Platform"), `"`+" \t"))
	switch {
	case strings.Contains(ch, "win"):
		return "windows"
	case strings.Contains(ch, "android"):
		return "android"
	case strings.Contains(ch, "ios"):
		return "ios"
	case strings.Contains(ch, "mac"):
		return "macos"
	case strings.Contains(ch, "linux"), strings.Contains(ch, "chrome os"), strings.Contains(ch, "cros"):
		return "linux"
	}
	ua := strings.ToLower(r.UserAgent())
	switch {
	case strings.Contains(ua, "android"):
		return "android"
	case strings.Contains(ua, "iphone"), strings.Contains(ua, "ipad"), strings.Contains(ua, "ipod"):
		return "ios"
	case strings.Contains(ua, "windows"), strings.Contains(ua, "win64"), strings.Contains(ua, "win32"), strings.Contains(ua, "wow64"):
		return "windows"
	case strings.Contains(ua, "macintosh"), strings.Contains(ua, "mac os x"):
		return "macos"
	case strings.Contains(ua, "linux"), strings.Contains(ua, "x11"), strings.Contains(ua, "cros"):
		return "linux"
	}
	return ""
}

// The page shows the subscription URL (QR and deep links), never raw server links: those would
// bypass the HWID limit (docs/ARCHITECTURE.md §8.4). Its look comes from service.SubPage.
var pageTmpl = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="robots" content="noindex"><meta name="referrer" content="no-referrer">{{if .FaviconURL}}<link rel="icon" type="image/svg+xml" href="{{.FaviconURL}}">{{end}}<title>{{.Heading}}</title>
<style>
:root{--accent:{{.Accent}}}
body{--bg:#191c20;--card:#23272c;--card2:#2b3036;--card3:#373b3e;--ink:#e6ecf0;--muted:#9ba8b4;--line:#393f46;--outline:#5a646e;
 --primary:color-mix(in oklab,var(--accent) 78%,#fff);--on-primary:#072224;
 --primary-soft:color-mix(in oklab,var(--accent) 16%,transparent);
 --pink:#f04a9d;--pink-soft:rgba(240,74,157,.16);
 --warn:#f5b041;--warn-bg:rgba(245,176,65,.14);
 --good:var(--primary);--bad:#f04a9d;--bad-bg:rgba(225,40,133,.16);
 --sh:0 4px 16px rgba(0,0,0,.28);color-scheme:dark}
body.light{--bg:#edf0f3;--card:#ffffff;--card2:#f3f5f8;--card3:#e6eaef;--ink:#24292e;--muted:#5c6670;--line:#d8dee5;--outline:#96a1ad;
 --primary:color-mix(in oklab,var(--accent) 70%,#000);--on-primary:#fff;
 --primary-soft:color-mix(in oklab,var(--accent) 13%,transparent);
 --pink:#d6247c;--pink-soft:rgba(214,36,124,.12);
 --warn:#b7791f;--warn-bg:rgba(183,121,31,.11);
 --bad:#c81d74;--bad-bg:rgba(200,29,116,.12);
 --sh:0 2px 10px rgba(36,41,46,.08);color-scheme:light}
@media (prefers-color-scheme:light){body.auto{--bg:#edf0f3;--card:#ffffff;--card2:#f3f5f8;--card3:#e6eaef;--ink:#24292e;--muted:#5c6670;--line:#d8dee5;--outline:#96a1ad;
 --primary:color-mix(in oklab,var(--accent) 70%,#000);--on-primary:#fff;
 --primary-soft:color-mix(in oklab,var(--accent) 13%,transparent);
 --pink:#d6247c;--pink-soft:rgba(214,36,124,.12);
 --warn:#b7791f;--warn-bg:rgba(183,121,31,.11);
 --bad:#c81d74;--bad-bg:rgba(200,29,116,.12);
 --sh:0 2px 10px rgba(36,41,46,.08);color-scheme:light}}
*{box-sizing:border-box;-webkit-tap-highlight-color:transparent}
[hidden]{display:none!important}
body{margin:0;min-height:100vh;background:var(--bg);color:var(--ink);font:14.5px/1.5 "Inter",system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;-webkit-font-smoothing:antialiased}
main{max-width:640px;margin:0 auto;padding:20px 16px calc(36px + env(safe-area-inset-bottom))}
svg{width:17px;height:17px;flex:none;fill:none;stroke:currentColor;stroke-width:1.9;stroke-linecap:round;stroke-linejoin:round}

.card{background:var(--card);border:1px solid var(--line);border-radius:12px;padding:18px;margin-bottom:14px}
.card-head{display:flex;align-items:center;justify-content:space-between;gap:10px;margin-bottom:14px;flex-wrap:wrap}
h1{font-size:21px;line-height:26px;font-weight:600;margin:0;letter-spacing:-.2px}
h2{font-size:15.5px;line-height:22px;font-weight:600;margin:0}
.muted{color:var(--muted);font-size:13px}.desc{color:var(--muted);white-space:pre-line;font-size:14px}

.hero{display:flex;align-items:center;justify-content:space-between;gap:14px;flex-wrap:wrap}
.hero-left{display:flex;align-items:center;gap:14px;min-width:0}
.hero-right{display:flex;align-items:center;gap:8px;flex-wrap:wrap}
.avatar{width:46px;height:46px;border-radius:10px;flex:none;display:grid;place-items:center;overflow:hidden;
 background:linear-gradient(135deg,var(--primary) 0%,var(--pink) 100%);color:#fff;font-size:20px;font-weight:700}
.avatar-img{width:100%;height:100%;object-fit:cover;display:block}
.avatar-fb{display:grid;place-items:center;width:100%;height:100%}
.chip{display:inline-flex;align-items:center;gap:6px;height:26px;padding:0 10px;border-radius:7px;font-size:12.5px;font-weight:500;background:var(--primary-soft);color:var(--primary);white-space:nowrap}
.chip:before{content:"";width:6px;height:6px;border-radius:50%;background:currentColor}
.chip.bad{background:var(--bad-bg);color:var(--bad)}
.chip.pink{background:var(--pink-soft);color:var(--pink)}
.chip.pink:before{display:none}
.lang-sw{display:inline-flex;align-items:center;background:var(--card2);border:1px solid var(--line);border-radius:7px;padding:2px;gap:2px}
.lang-sw a{font-size:11.5px;font-weight:600;line-height:1;padding:5px 7px;border-radius:5px;color:var(--muted);text-decoration:none;transition:background .15s,color .15s}
.lang-sw a:hover{color:var(--ink)}
.lang-sw a.on{background:var(--primary-soft);color:var(--primary)}

.alert{display:flex;gap:11px;align-items:center;border-radius:10px;padding:13px 15px;margin-bottom:14px;border:1px solid var(--line);font-size:13.5px;flex-wrap:wrap}
.alert svg{align-self:flex-start;margin-top:2px}
.alert-body{flex:1;min-width:180px}
.alert-title{font-weight:600;line-height:1.35}
.alert-text{color:var(--muted);font-size:13px;line-height:1.45;margin-top:2px}
.alert-bad{background:var(--bad-bg);border-color:color-mix(in oklab,var(--bad) 40%,transparent)}
.alert-bad svg,.alert-bad .alert-title{color:var(--bad)}
.alert-bad .alert-text{color:var(--ink);opacity:.9}
.alert-warn{background:var(--warn-bg);border-color:color-mix(in oklab,var(--warn) 42%,transparent)}
.alert-warn svg,.alert-warn .alert-title{color:var(--warn)}
.alert-warn .alert-text{color:var(--ink);opacity:.9}
.alert-hint{background:var(--card2);border-color:var(--line)}
.alert-hint svg{color:var(--primary)}
.alert-hint .alert-text{margin-top:0;color:var(--ink)}

.is-inactive{opacity:.62;transition:opacity .2s}
.is-inactive:hover{opacity:.88}

.ann{display:flex;gap:11px;align-items:flex-start;border-radius:10px;padding:13px 15px;margin-bottom:14px;
 background:var(--primary-soft);border:1px solid color-mix(in oklab,var(--primary) 30%,transparent);color:var(--ink);text-decoration:none;white-space:pre-line;font-size:13.5px}
.ann svg{color:var(--primary);margin-top:2px}

.kpis{display:grid;grid-template-columns:1fr 1fr;gap:12px;margin-bottom:14px}
.kpi{background:var(--card);border:1px solid var(--line);border-radius:12px;padding:15px 16px}
.kpi .k{color:var(--muted);font-size:12px;margin-bottom:4px}
.kpi .v{font-size:17px;font-weight:600;font-variant-numeric:tabular-nums;line-height:1.3}
.kpi .s{color:var(--muted);font-size:12px;margin-top:4px}
.bar{height:5px;border-radius:3px;background:var(--card3);overflow:hidden;margin-top:8px}
.bar i{display:block;height:100%;border-radius:3px;background:var(--primary)}

.page-cols{display:flex;flex-direction:column}
.col-main,.col-side{display:contents}

/* Traffic chart */
.chart-info{font-size:12.5px;color:var(--muted);font-variant-numeric:tabular-nums}
.chart-info b{color:var(--ink);font-weight:600}
.chart-bars{display:grid;grid-template-columns:repeat(14,minmax(0,1fr));gap:5px;align-items:end;height:108px;padding:6px 0 2px}
.day-col{display:flex;flex-direction:column;align-items:center;gap:5px;height:100%;justify-content:flex-end;cursor:pointer;border:0;background:none;padding:0;color:inherit;font:inherit}
.day-track{width:100%;height:84px;border-radius:5px;background:var(--card2);display:flex;flex-direction:column;justify-content:flex-end;overflow:hidden;padding:1px;transition:background .15s,box-shadow .15s}
.day-col:hover .day-track,.day-col.on .day-track{box-shadow:0 0 0 1.5px var(--pink)}
.day-up{width:100%;background:var(--pink);border-radius:3px 3px 0 0;min-height:0}
.day-down{width:100%;background:var(--primary);border-radius:2px 2px 3px 3px;min-height:0}
.day-lbl{font-size:10px;color:var(--muted);font-variant-numeric:tabular-nums;line-height:1}
.day-col.on .day-lbl{color:var(--ink);font-weight:600}
.legend{display:flex;gap:14px;font-size:12px;color:var(--muted);margin-top:10px;align-items:center;flex-wrap:wrap}
.legend i{display:inline-block;width:9px;height:9px;border-radius:3px;margin-right:5px;vertical-align:-1px}

/* Connect: copy bar + collapsible QR on mobile */
.connect-grid{display:flex;flex-direction:column;gap:12px}
.connect-link{min-width:0;order:1}
.qr-box{order:2}
.qr-toggle{list-style:none;cursor:pointer;display:flex;align-items:center;justify-content:space-between;gap:8px;
 padding:9px 12px;border-radius:8px;background:var(--card2);border:1px solid var(--line);font-size:13px;font-weight:500;color:var(--ink);user-select:none}
.qr-toggle::-webkit-details-marker{display:none}
.qr-toggle:after{content:"";width:7px;height:7px;border-right:1.8px solid var(--muted);border-bottom:1.8px solid var(--muted);transform:rotate(45deg);transition:transform .15s;margin-right:3px}
.qr-box[open] .qr-toggle:after{transform:rotate(-135deg)}
.qr-wrap{background:#fff;padding:8px;border-radius:10px;width:156px;height:156px;margin:12px auto 0}
.qr-wrap img{display:block;width:100%;height:100%}
.copy{display:flex;gap:6px;align-items:center;background:var(--bg);border:1px solid var(--line);border-radius:8px;padding:5px 5px 5px 11px}
.copy input{flex:1;min-width:0;border:0;background:none;color:var(--primary);font:12.5px "JetBrains Mono",ui-monospace,monospace;outline:none;padding:6px 0}
.copy-hint{margin-top:8px;font-size:12.5px;color:var(--warn)}

.btn,button.btn{display:inline-flex;align-items:center;justify-content:center;gap:7px;height:36px;padding:0 14px;border-radius:8px;border:1px solid transparent;
 background:var(--primary);color:var(--on-primary);text-decoration:none;font:600 13.5px/1 inherit;cursor:pointer;white-space:nowrap;transition:filter .15s,background .15s,border-color .15s}
.btn:hover{filter:brightness(1.06)}
.btn:active{filter:brightness(.95)}
.btn.sec{background:var(--card2);color:var(--ink);border-color:var(--line);font-weight:500}
.btn.sec:hover{border-color:var(--outline);filter:none}
.btn.ghost{background:transparent;color:var(--muted);padding:0 10px;font-weight:500}
.btn.ghost:hover{color:var(--ink);background:var(--card2);filter:none}
.btn.danger{background:transparent;color:var(--bad);border-color:color-mix(in oklab,var(--bad) 40%,transparent);height:32px;padding:0 10px;font-size:12.5px;font-weight:500}
.btn.danger.arm{background:var(--bad);color:#fff;border-color:transparent}
.btn.wide{display:flex;width:100%;height:42px}
.btn.sm{height:32px;padding:0 11px;font-size:13px}

/* OS tabs (subtle Miku pink active highlight like panel sidebar) */
.os-tabs{display:flex;flex-wrap:wrap;gap:6px;margin-bottom:14px}
.os-tab{flex:none;height:34px;padding:0 12px;border-radius:8px;border:1px solid var(--line);background:var(--card2);color:var(--muted);
 font:500 13px/1 inherit;cursor:pointer;display:inline-flex;align-items:center;gap:6px;transition:background .15s,color .15s,border-color .15s}
.os-tab:hover{color:var(--ink)}
.os-tab.on{background:var(--pink-soft);border-color:color-mix(in oklab,var(--pink) 45%,transparent);color:var(--ink);font-weight:600}
.os-dot{width:6px;height:6px;border-radius:50%;background:var(--pink);display:none}
.os-tab.detected .os-dot{display:inline-block}

.apps{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:10px}
.app{background:var(--card2);border:1px solid var(--line);border-radius:10px;padding:14px;display:flex;flex-direction:column;gap:10px}
.app.rec{border-color:color-mix(in oklab,var(--primary) 55%,transparent);background:color-mix(in oklab,var(--accent) 8%,var(--card2))}
.app-top{display:flex;align-items:center;justify-content:space-between;gap:6px}
.app b{font-size:14.5px;font-weight:600}
.rec-tag{font-size:11px;font-weight:600;padding:2px 7px;border-radius:6px;background:var(--primary-soft);color:var(--primary)}
.app .note{font-size:12.5px;color:var(--muted);margin-top:-4px;line-height:1.4}
.app-actions{display:flex;gap:8px;margin-top:auto;flex-wrap:wrap}
.app-actions .btn{flex:1}
.app-hint{font-size:12px;color:var(--warn);line-height:1.4;margin-top:-2px}

.guide{margin-top:14px;padding:14px 16px;border-radius:10px;background:var(--bg);border:1px solid var(--line)}
.guide-title{font-size:13px;font-weight:600;margin-bottom:8px;color:var(--ink)}
.guide ol{margin:0;padding-left:18px;color:var(--muted);font-size:13px;line-height:1.55}
.guide li+li{margin-top:4px}
.steps{white-space:pre-line;color:var(--muted);font-size:13px;line-height:1.55}

/* Devices list */
.dev-list{display:flex;flex-direction:column;gap:8px}
.dev-row{display:flex;align-items:center;justify-content:space-between;gap:10px;padding:11px 13px;border-radius:10px;background:var(--card2);border:1px solid var(--line)}
.dev-info{min-width:0}
.dev-name{font-size:13.5px;font-weight:500;display:flex;align-items:center;gap:6px;flex-wrap:wrap}
.dev-app{font-size:11px;font-weight:600;padding:1px 6px;border-radius:5px;background:var(--primary-soft);color:var(--primary)}
.dev-meta{font-size:12px;color:var(--muted);margin-top:2px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.dev-id{font-size:11px;color:var(--muted);opacity:.72;margin-top:2px;font-family:"JetBrains Mono",ui-monospace,monospace;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.empty-dev{color:var(--muted);font-size:13px;padding:8px 2px}
.dev-hint{margin-top:10px;font-size:12px;color:var(--muted);line-height:1.45}

/* Locations */
.loc-list{display:flex;flex-wrap:wrap;gap:7px}
.loc-chip{display:inline-flex;align-items:center;padding:5px 10px;border-radius:8px;background:var(--card2);border:1px solid var(--line);font-size:12.5px;color:var(--ink)}

.foot{text-align:center;color:var(--muted);font-size:12.5px;margin-top:18px;white-space:pre-line}

/* Mobile-first action order: Apps -> Connect -> Devices -> Chart -> Locations -> Support */
.sec-apps{order:1}
.sec-connect{order:2}
.sec-devices{order:3}
.sec-chart{order:4}
.sec-locations{order:5}
.sec-support{order:6}

@media (min-width:900px){
  main{max-width:1080px;padding:28px 24px 48px}
  .card{padding:20px;margin-bottom:0}
  .hero{margin-bottom:16px}
  .alert{margin-bottom:16px}
  .desc{margin-bottom:16px}
  .ann{margin-bottom:16px}
  .kpis{gap:16px;margin-bottom:18px}
  .page-cols{display:grid;grid-template-columns:minmax(0,1.18fr) minmax(350px,.82fr);gap:18px;align-items:start}
  .col-main,.col-side{display:flex;flex-direction:column;gap:16px;min-width:0}
  .sec-chart,.sec-connect,.sec-apps,.sec-devices,.sec-locations,.sec-support{order:initial}
  .connect-grid{display:grid;grid-template-columns:156px minmax(0,1fr);gap:16px;align-items:center}
  .qr-box{order:0}
  .connect-link{order:1}
  .qr-toggle{display:none}
  .qr-wrap{margin:0}
}

@media (max-width:560px){
  main{padding:14px 12px calc(28px + env(safe-area-inset-bottom))}
  .card{padding:15px}
  .kpis{grid-template-columns:1fr 1fr;gap:10px}
  .kpi{padding:13px 14px}
  .kpi .v{font-size:15.5px}
  .apps{grid-template-columns:1fr}
  .chart-bars{gap:3px;height:96px}
  .day-track{height:72px}
  .day-lbl{font-size:9px}
  .copy{flex-wrap:wrap}
  .copy .btn{width:100%}
}
@media (prefers-reduced-motion:reduce){*{transition:none!important}}
</style></head><body class="{{.Theme}}"><main>

<div class="card hero">
  <div class="hero-left">
    <div class="avatar">{{if .LogoURL}}<img class="avatar-img" src="{{.LogoURL}}" alt=""><span class="avatar-fb" hidden>{{.Initial}}</span>{{else}}{{.Initial}}{{end}}</div>
    <div style="min-width:0">
      <h1>{{.Heading}}</h1>
      <div class="muted" style="overflow:hidden;text-overflow:ellipsis">{{.Username}}</div>
    </div>
  </div>
  <div class="hero-right">
    <span class="chip{{if not .Active}} bad{{end}}">{{.Status}}</span>
    <nav class="lang-sw" aria-label="Language"><a href="{{.LangURLRU}}"{{if eq .Lang "ru"}} class="on"{{end}}>RU</a><a href="{{.LangURLEN}}"{{if eq .Lang "en"}} class="on"{{end}}>EN</a></nav>
  </div>
</div>

{{if not .Active}}
<div class="alert alert-bad" role="alert">
  <svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/><path d="M12 8v4M12 16h.01"/></svg>
  <div class="alert-body">
    <div class="alert-title">{{.InactiveTitle}}</div>
    {{if .InactiveText}}<div class="alert-text">{{.InactiveText}}</div>{{end}}
  </div>
  {{if .SupportURL}}<a class="btn sm sec" href="{{.SupportURL}}"{{if .Preview}} target="_blank"{{end}} rel="noopener noreferrer">{{.T.Support}}</a>{{end}}
</div>
{{end}}

{{if .DeviceLimitFull}}
<div class="alert alert-warn" id="hwid-full-banner" role="alert">
  <svg viewBox="0 0 24 24"><path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0zM12 9v4M12 17h.01"/></svg>
  <div class="alert-body">
    <div class="alert-title">{{.DeviceFullTitle}}</div>
    <div class="alert-text">{{.DeviceFullText}}</div>
  </div>
  <a class="btn sm sec" href="#sec-devices">{{.T.ManageDevices}}</a>
</div>
{{end}}

<div class="alert alert-hint" id="webview-hint" hidden>
  <svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/><path d="M12 16v-4M12 8h.01"/></svg>
  <div class="alert-body"><div class="alert-text">{{.T.WebViewHint}}</div></div>
</div>

{{if .Description}}<div class="card desc">{{.Description}}</div>{{end}}
{{if .Announce}}{{if .AnnounceURL}}<a class="ann" href="{{.AnnounceURL}}"{{if .Preview}} target="_blank"{{end}} rel="noopener noreferrer"><svg viewBox="0 0 24 24"><path d="M3 11v2a1 1 0 0 0 1 1h2l5 4V6L6 10H4a1 1 0 0 0-1 1zM15.5 8.5a5 5 0 0 1 0 7"/></svg><span>{{.Announce}}</span></a>{{else}}<div class="ann"><svg viewBox="0 0 24 24"><path d="M3 11v2a1 1 0 0 0 1 1h2l5 4V6L6 10H4a1 1 0 0 0-1 1zM15.5 8.5a5 5 0 0 1 0 7"/></svg><span>{{.Announce}}</span></div>{{end}}{{end}}

{{if .ShowTraffic}}
<div class="kpis">
  <div class="kpi">
    <div class="k">{{.T.Traffic}}</div>
    <div class="v">{{.Used}} <span class="muted" style="font-weight:400">/ {{.Limit}}</span></div>
    {{if .Percent}}<div class="bar"><i style="width:{{.Percent}}%"></i></div>{{end}}
    {{if .ResetNote}}<div class="s">{{.ResetNote}}</div>{{end}}
  </div>
  <div class="kpi">
    <div class="k">{{.T.ValidUntil}}</div>
    <div class="v">{{.Expire}}</div>
    {{if .DaysLeft}}<div class="s">{{.DaysLeft}}</div>{{end}}
  </div>
</div>
{{end}}

<div class="page-cols">
<div class="col-main">
{{if .Apps}}
<div class="card sec-apps{{if not .Active}} is-inactive{{end}}">
  <div class="card-head">
    <h2 id="apps-h">{{.T.Apps}}</h2>
    <span class="chip pink" id="os-badge"{{if not .DetectedOSName}} style="display:none"{{end}}>{{if .DetectedOSName}}{{.T.YourOS}}{{.DetectedOSName}}{{end}}</span>
  </div>
  <div class="os-tabs" id="os-tabs" role="tablist">
    <button type="button" class="os-tab{{if eq .ActiveOS "ios"}} on{{end}}{{if eq .DetectedOS "ios"}} detected{{end}}" data-os="ios"><span class="os-dot"></span>iOS</button>
    <button type="button" class="os-tab{{if eq .ActiveOS "android"}} on{{end}}{{if eq .DetectedOS "android"}} detected{{end}}" data-os="android"><span class="os-dot"></span>Android</button>
    <button type="button" class="os-tab{{if eq .ActiveOS "windows"}} on{{end}}{{if eq .DetectedOS "windows"}} detected{{end}}" data-os="windows"><span class="os-dot"></span>Windows</button>
    <button type="button" class="os-tab{{if eq .ActiveOS "macos"}} on{{end}}{{if eq .DetectedOS "macos"}} detected{{end}}" data-os="macos"><span class="os-dot"></span>macOS</button>
    <button type="button" class="os-tab{{if eq .ActiveOS "linux"}} on{{end}}{{if eq .DetectedOS "linux"}} detected{{end}}" data-os="linux"><span class="os-dot"></span>Linux</button>
  </div>
  <div class="apps" id="apps-grid">
    {{range .Apps}}
    <div class="app{{if .Recommended}} rec{{end}}" data-id="{{.ID}}" data-p="{{.Platforms}}" data-has-link="{{if .Link}}1{{else}}0{{end}}"{{if .Hidden}} style="display:none"{{end}}>
      <div class="app-top"><b>{{.Name}}</b><span class="rec-tag"{{if not .Recommended}} style="display:none"{{end}}>{{$.T.Recommended}}</span></div>
      {{if .Note}}<span class="note">{{.Note}}</span>{{else if not .Link}}<span class="note">{{$.T.CopyOnlyNote}}</span>{{end}}
      <div class="app-actions">
        {{if .Link}}<a class="btn sm app-add" href="{{.Link}}"{{if $.Preview}} target="_blank" rel="noopener noreferrer"{{end}}><svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg>{{$.T.Add}}</a>{{else}}<button type="button" class="btn sm app-copy"><svg viewBox="0 0 24 24"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/></svg><span>{{$.T.CopyLink}}</span></button>{{end}}
        {{if .HasAnyDownload}}<a class="btn sec sm app-dl"{{if .Download}} href="{{.Download}}"{{else}} style="display:none"{{end}}{{if .DownloadDefault}} data-dl-default="{{.DownloadDefault}}"{{end}}{{if .DownloadIOS}} data-dl-ios="{{.DownloadIOS}}"{{end}}{{if .DownloadAndroid}} data-dl-android="{{.DownloadAndroid}}"{{end}}{{if .DownloadWindows}} data-dl-windows="{{.DownloadWindows}}"{{end}}{{if .DownloadMacOS}} data-dl-macos="{{.DownloadMacOS}}"{{end}}{{if .DownloadLinux}} data-dl-linux="{{.DownloadLinux}}"{{end}} target="_blank" rel="noopener noreferrer"><svg viewBox="0 0 24 24"><path d="M12 4v11m-5-5 5 5 5-5M5 20h14"/></svg>{{$.T.DownloadBtn}}</a>{{end}}
      </div>
    </div>
    {{end}}
  </div>
  {{if .ShowInstructions}}
  <div class="guide">
    <div class="guide-title" id="guide-title">{{if .ActiveOSName}}{{.T.HowToConnectOn}}{{.ActiveOSName}}{{else}}{{.T.HowToConnect}}{{end}}</div>
    {{if .Instructions}}<div class="steps">{{.Instructions}}</div>{{else}}
    <ol id="guide-steps">
      <li>{{.T.Step1}}</li>
      <li id="guide-step-2">{{if .ActiveOSCopyOnly}}{{.T.Step2Copy}}{{else}}{{.T.Step2}}{{end}}</li>
      <li>{{.T.Step3}}</li>
    </ol>{{end}}
  </div>
  {{end}}
</div>
{{else if and .ShowInstructions .Instructions}}
<div class="card sec-apps{{if not .Active}} is-inactive{{end}}"><div class="card-head"><h2>{{.T.HowToConnect}}</h2></div><div class="steps">{{.Instructions}}</div></div>
{{end}}

<div class="card sec-connect{{if not .Active}} is-inactive{{end}}">
  <div class="card-head">
    <h2>{{.T.Connection}}</h2>
    <span class="muted">{{.T.LinkAndQR}}</span>
  </div>
  <div class="{{if .QR}}connect-grid{{end}}">
    {{if .QR}}
    <details class="qr-box" id="qr-box"{{if not .MobileQRCollapsed}} open{{end}}>
      <summary class="qr-toggle"><span>{{.T.QRForAnotherDevice}}</span></summary>
      <div class="qr-wrap"><img src="data:image/png;base64,{{.QR}}" alt="{{.T.QRAlt}}"></div>
    </details>
    {{end}}
    <div class="connect-link">
      <div class="muted" style="margin-bottom:8px">{{.T.ScanOrCopy}}</div>
      <div class="copy">
        <input id="u" readonly value="{{.URL}}" aria-label="{{.T.SubLinkLabel}}">
        <button id="c" type="button" class="btn sm"><svg viewBox="0 0 24 24"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/></svg><span>{{.T.Copy}}</span></button>
      </div>
      <div class="copy-hint" id="copy-hint" hidden>{{.T.CopyManualHint}}</div>
    </div>
  </div>
</div>
</div>

<div class="col-side">
{{if and .ShowTraffic .ShowChart .ChartHasData .Daily}}
<div class="card sec-chart">
  <div class="card-head">
    <h2>{{.T.TrafficByDay}}</h2>
    <div class="chart-info" id="chart-info">{{.T.Max}}: <b>{{.ChartMax}}</b></div>
  </div>
  <div class="chart-bars" id="chart-bars">
    {{range $i, $d := .Daily}}
    <button type="button" class="day-col" data-date="{{$d.Date}}" data-down="{{$d.HumanDown}}" data-up="{{$d.HumanUp}}" data-total="{{$d.HumanTotal}}" title="{{$d.Date}}: {{$d.HumanTotal}}">
      <div class="day-track">
        {{if $d.UpPct}}<div class="day-up" style="height:{{$d.UpPct}}%"></div>{{end}}
        {{if $d.DownPct}}<div class="day-down" style="height:{{$d.DownPct}}%"></div>{{end}}
      </div>
      <span class="day-lbl">{{$d.Label}}</span>
    </button>
    {{end}}
  </div>
  <div class="legend">
    <span><i style="background:var(--primary)"></i>{{.T.Download}}</span>
    <span><i style="background:var(--pink)"></i>{{.T.Upload}}</span>
    <span class="muted" style="margin-left:auto">{{.T.Days14}}</span>
  </div>
</div>
{{end}}

{{if .ShowDevices}}
<div class="card sec-devices" id="sec-devices" data-base="{{.DeviceActionBase}}" data-limit="{{.DeviceLimit}}">
  <div class="card-head">
    <h2>{{.T.DevicesTitle}}</h2>
    <span class="muted" id="dev-counter">{{if .HWIDOff}}{{.T.CheckDisabled}}{{else if .DeviceLimit}}{{len .Devices}} {{.T.Of}} {{.DeviceLimit}}{{else}}{{len .Devices}} {{.T.Connected}}{{end}}</span>
  </div>
  <div class="dev-list" id="dev-list">
    {{if not .Devices}}
    <div class="empty-dev">{{.T.DevicesEmpty}}</div>
    {{else}}
    {{range .Devices}}
    <div class="dev-row" data-id="{{.ID}}">
      <div class="dev-info">
        <div class="dev-name"><span>{{.Title}}</span>{{if .App}}<span class="dev-app">{{.App}}</span>{{end}}</div>
        {{if or .Meta .LastSeen}}<div class="dev-meta">{{.Meta}}{{if and .Meta .LastSeen}} · {{end}}{{.LastSeen}}</div>{{end}}
        {{if .HWID}}<div class="dev-id">{{.HWID}}</div>{{end}}
      </div>
      {{if $.DeviceActionBase}}
      <button type="button" class="btn danger dev-del" data-id="{{.ID}}">{{$.T.Delete}}</button>
      {{end}}
    </div>
    {{end}}
    {{end}}
  </div>
  {{if .DeviceNote}}<div class="dev-hint">{{.DeviceNote}}</div>{{end}}
</div>
{{end}}

{{if and .ShowLocations .Active .Locations}}
<div class="card sec-locations">
  <div class="card-head">
    <h2>{{.T.LocationsTitle}}</h2>
    <span class="muted">{{len .Locations}}</span>
  </div>
  <div class="loc-list">
    {{range .Locations}}<span class="loc-chip">{{.}}</span>{{end}}
  </div>
</div>
{{end}}

{{if .SupportURL}}<div class="sec-support"><a class="btn sec wide" href="{{.SupportURL}}"{{if .Preview}} target="_blank"{{end}} rel="noopener noreferrer"><svg viewBox="0 0 24 24"><path d="M21 12a8 8 0 0 1-11.6 7.1L4 20l1-4.6A8 8 0 1 1 21 12z"/></svg>{{.T.Support}}</a></div>{{end}}
</div>
</div>

{{if .Footer}}<div class="foot">{{.Footer}}</div>{{end}}
</main>
<script id="sub-cfg" type="application/json">{{.ConfigJSON}}</script>
{{if .ScriptURL}}<script src="{{.ScriptURL}}" defer></script>{{end}}
</body></html>`))

// PageText holds localized UI labels of the public subscription page.
type PageText struct {
	Traffic, ValidUntil, TrafficByDay, Max, NoDataYet      string
	Download, Upload, Days14                               string
	Connection, LinkAndQR, QRAlt, ScanOrCopy, SubLinkLabel string
	QRForAnotherDevice, CopyManualHint                     string
	Copy, Copied, CopyLink, CopyOnlyNote                   string
	Apps, Recommended, Add, DownloadBtn                    string
	HowToConnect, HowToConnectOn, YourOS                   string
	Step1, Step2, Step2Copy, Step3                         string
	AppFallbackHint, WebViewHint                           string
	DevicesTitle, CheckDisabled, Of, Connected             string
	DevicesEmpty, NoLinkedDevices, Delete, Sure, Error     string
	ManageDevices, LocationsTitle                          string
	Support                                                string
}

var pageTextRU = PageText{
	Traffic: "Трафик", ValidUntil: "Действует до", TrafficByDay: "Трафик по дням",
	Max: "Макс", NoDataYet: "Пока нет данных",
	Download: "Скачивание", Upload: "Отдача", Days14: "14 дней",
	Connection: "Подключение", LinkAndQR: "Ссылка и QR-код", QRAlt: "QR-код подписки",
	QRForAnotherDevice: "QR-код для другого устройства",
	CopyManualHint:     "Не удалось скопировать автоматически — выделите ссылку выше и скопируйте вручную.",
	ScanOrCopy:         "Отсканируйте QR-код в приложении или скопируйте ссылку подписки:", SubLinkLabel: "Ссылка подписки",
	Copy: "Копировать", Copied: "Скопировано", CopyLink: "Скопировать ссылку",
	CopyOnlyNote: "Добавляется вручную: скопируйте ссылку и вставьте в приложении",
	Apps:         "Приложения", Recommended: "Рекомендуем", Add: "Добавить", DownloadBtn: "Скачать",
	HowToConnect: "Как подключиться", HowToConnectOn: "Как подключиться на ", YourOS: "Ваша ОС: ",
	Step1:           "Установите рекомендованное приложение кнопкой «Скачать».",
	Step2:           "Вернитесь на эту страницу и нажмите «Добавить» — подписка загрузится автоматически.",
	Step2Copy:       "Нажмите «Скопировать ссылку» и импортируйте подписку из буфера обмена в приложении.",
	Step3:           "Выберите сервер в приложении и включите подключение.",
	AppFallbackHint: "Приложение не открылось? Сначала установите его кнопкой «Скачать» или скопируйте ссылку.",
	WebViewHint:     "Откройте страницу в Safari или Chrome, если кнопка приложения не срабатывает.",
	DevicesTitle:    "Устройства", CheckDisabled: "Проверка отключена", Of: "из", Connected: "подключено",
	DevicesEmpty:    "Устройства появятся здесь после первого подключения приложения.",
	NoLinkedDevices: "Привязанных устройств нет.", Delete: "Удалить", Sure: "Точно?", Error: "Ошибка",
	ManageDevices: "К устройствам", LocationsTitle: "Доступные локации",
	Support: "Поддержка",
}

var pageTextEN = PageText{
	Traffic: "Traffic", ValidUntil: "Valid until", TrafficByDay: "Traffic by day",
	Max: "Max", NoDataYet: "No data yet",
	Download: "Download", Upload: "Upload", Days14: "14 days",
	Connection: "Connect", LinkAndQR: "Link and QR code", QRAlt: "Subscription QR code",
	QRForAnotherDevice: "QR code for another device",
	CopyManualHint:     "Could not copy automatically — select the link above and copy it manually.",
	ScanOrCopy:         "Scan the QR code in your app or copy the subscription link:", SubLinkLabel: "Subscription link",
	Copy: "Copy", Copied: "Copied", CopyLink: "Copy link",
	CopyOnlyNote: "Manual import: copy the link and paste it in the app",
	Apps:         "Apps", Recommended: "Recommended", Add: "Add", DownloadBtn: "Download",
	HowToConnect: "How to connect", HowToConnectOn: "How to connect on ", YourOS: "Your OS: ",
	Step1:           "Install the recommended app using the “Download” button.",
	Step2:           "Return to this page and tap “Add” — the subscription will import automatically.",
	Step2Copy:       "Click “Copy link” and import the subscription from clipboard in the app.",
	Step3:           "Pick a server in the app and turn the connection on.",
	AppFallbackHint: "App didn’t open? Install it first using “Download” or copy the link.",
	WebViewHint:     "Open this page in Safari or Chrome if the app button does not work.",
	DevicesTitle:    "Devices", CheckDisabled: "Check disabled", Of: "of", Connected: "connected",
	DevicesEmpty:    "Devices will appear here after the first app connection.",
	NoLinkedDevices: "No linked devices.", Delete: "Remove", Sure: "Sure?", Error: "Error",
	ManageDevices: "Manage devices", LocationsTitle: "Available locations",
	Support: "Support",
}

type pageApp struct {
	ID, Name, Note, Platforms string
	Link                      template.URL
	Download                  template.URL
	DownloadDefault           string
	DownloadIOS               string
	DownloadAndroid           string
	DownloadWindows           string
	DownloadMacOS             string
	DownloadLinux             string
	HasAnyDownload            bool
	Recommended               bool
	Hidden                    bool
}

func (a pageApp) downloadForOS(osName string) template.URL {
	var raw string
	switch osName {
	case "ios":
		raw = a.DownloadIOS
	case "android":
		raw = a.DownloadAndroid
	case "windows":
		raw = a.DownloadWindows
	case "macos":
		raw = a.DownloadMacOS
	case "linux":
		raw = a.DownloadLinux
	}
	if raw == "" {
		raw = a.DownloadDefault
	}
	return safeWebURL(raw, false)
}

type pageDevice struct {
	ID       int64
	Title    string
	App      string
	Meta     string
	HWID     string
	LastSeen string
}

type pageDay struct {
	Date       string
	Label      string
	DownPct    int
	UpPct      int
	HumanDown  string
	HumanUp    string
	HumanTotal string
}

type pageSource struct {
	user   store.User
	subURL string
	basics service.SubBasics
	page   service.SubPage
	now    time.Time
}

// PageData is everything the subscription page shows.
type PageData struct {
	Lang string
	T    PageText
	// Preview opens links outside the panel's iframe; failed external protocol
	// launches must not replace the preview with a browser error page.
	Preview                               bool
	Heading, Username, Description, Theme string
	Initial                               string
	LogoURL                               template.URL
	FaviconURL                            template.URL
	Accent                                template.CSS
	LangURLRU                             string
	LangURLEN                             string
	Announce                              string
	AnnounceURL                           template.URL
	ShowTraffic                           bool
	ShowChart                             bool
	ShowInstructions                      bool
	ShowLocations                         bool
	Status                                string
	StatusCode                            string
	Active                                bool
	InactiveTitle                         string
	InactiveText                          string
	Used, Limit, Expire, DaysLeft         string
	ResetStrategy                         string
	ResetNote                             string
	Percent                               int
	QR                                    string
	MobileQRCollapsed                     bool
	URL                                   string
	Apps                                  []pageApp
	Instructions, Footer                  string
	SupportURL                            template.URL

	DetectedOS       string
	DetectedOSName   string
	ActiveOS         string
	ActiveOSName     string
	ActiveOSCopyOnly bool
	ScriptURL        string
	ConfigJSON       template.JS

	Daily            []pageDay
	ChartMax         string
	ChartHasData     bool
	ShowDevices      bool
	HWIDOff          bool
	DeviceLimit      int
	DeviceLimitFull  bool
	DeviceFullTitle  string
	DeviceFullText   string
	HWIDInactiveDays int
	IPLimit          int
	DeviceNote       string
	DeviceActionBase string
	Devices          []pageDevice
	Locations        []string

	devicesDisabled bool
	src             *pageSource
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func validScheme(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isRest := isAlpha || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'
		if i == 0 && !isAlpha {
			return false
		}
		if i > 0 && !isRest {
			return false
		}
	}
	return true
}

func safeHTTPSURL(s string) template.URL {
	s = strings.TrimSpace(s)
	if s == "" || hasControlRune(s) || strings.ContainsAny(s, " \t") {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return ""
	}
	return template.URL(s) // #nosec G203 -- https-only URL validated above
}

func safeWebURL(s string, allowSupportSchemes bool) template.URL {
	s = strings.TrimSpace(s)
	if s == "" || hasControlRune(s) {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "http":
		if u.Host == "" {
			return ""
		}
	case "tg", "mailto":
		if !allowSupportSchemes {
			return ""
		}
	default:
		return ""
	}
	return template.URL(s) // #nosec G203 -- scheme validated against allowlist above
}

func safeURL(s string) template.URL {
	s = strings.TrimSpace(s)
	if s == "" || hasControlRune(s) {
		return ""
	}
	// Reject HTML entities before the scheme separator so html/template's urlNormalizer
	// cannot pass through entity-encoded schemes such as &#106;avascript:.
	unescaped := strings.TrimSpace(html.UnescapeString(s))
	if unescaped == "" || hasControlRune(unescaped) {
		return ""
	}
	colon := strings.IndexByte(s, ':')
	if colon <= 0 {
		return ""
	}
	if strings.ContainsRune(s[:colon], '&') {
		return ""
	}
	scheme := strings.ToLower(s[:colon])
	if !validScheme(scheme) {
		return ""
	}
	switch scheme {
	case "javascript", "data", "vbscript", "blob", "file":
		return ""
	}
	uColon := strings.IndexByte(unescaped, ':')
	if uColon <= 0 {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(unescaped[:uColon])) {
	case "javascript", "data", "vbscript", "blob", "file":
		return ""
	}
	return template.URL(s) // #nosec G203 -- deep links of app schemes; scheme syntax and dangerous/entity-encoded schemes are validated above
}

func buildFaviconURL(accent, initial string) template.URL {
	if !accentRe(accent) {
		accent = "#39c5bb"
	}
	ch := strings.TrimSpace(initial)
	if ch == "" {
		ch = "V"
	}
	svg := fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" rx="16" fill="%s"/><text x="32" y="43" text-anchor="middle" font-family="system-ui,sans-serif" font-size="34" font-weight="700" fill="#ffffff">%s</text></svg>`,
		accent, html.EscapeString(ch),
	)
	return template.URL("data:image/svg+xml," + url.PathEscape(svg)) // #nosec G203 -- static SVG with validated hex accent and escaped single rune
}

// BuildPage prepares the page for a user with a page config in Russian.
func BuildPage(u *store.User, subURL string, b service.SubBasics, p service.SubPage, now time.Time) (PageData, error) {
	return BuildPageLang(u, subURL, b, p, now, "ru")
}

// BuildPageLang prepares the page for a user with a page config localized to lang ("ru" or "en").
func BuildPageLang(u *store.User, subURL string, b service.SubBasics, p service.SubPage, now time.Time, lang string) (PageData, error) {
	if lang != "en" {
		lang = "ru"
	}
	v := UserVarsLang(u, subURL, b, now, lang)
	accent := p.Accent
	if !accentRe(accent) {
		accent = "#39c5bb"
	}
	heading := strings.TrimSpace(v.Expand(p.Heading))
	if heading == "" {
		heading = b.Title
	}
	d := PageData{
		Lang:             lang,
		T:                pageTextFor(lang),
		Heading:          heading,
		Username:         u.Username,
		Description:      v.Expand(p.Description),
		Theme:            p.Theme,
		Accent:           template.CSS(accent),
		LogoURL:          safeHTTPSURL(p.LogoURL),
		Announce:         b.Announce,
		AnnounceURL:      safeWebURL(b.AnnounceURL, false),
		ShowTraffic:      p.ShowTraffic,
		ShowChart:        p.ShowChartEnabled(),
		ShowInstructions: p.ShowInstructionsEnabled(),
		ShowLocations:    p.ShowLocationsEnabled(),
		Status:           v["status"],
		StatusCode:       u.Status,
		Active:           u.Status == store.StatusActive,
		Used:             v["used"],
		Limit:            v["limit"],
		Expire:           v["expire_date"],
		ResetStrategy:    u.ResetStrategy,
		URL:              subURL,
		Instructions:     v.Expand(p.Instructions),
		Footer:           v.Expand(p.Footer),
		SupportURL:       safeWebURL(b.SupportURL, true),
		devicesDisabled:  !p.ShowDevicesEnabled(),
		src: &pageSource{
			user:   *u,
			subURL: subURL,
			basics: b,
			page:   p,
			now:    now,
		},
	}
	for _, r := range d.Heading {
		d.Initial = strings.ToUpper(string(r))
		break
	}
	d.FaviconURL = buildFaviconURL(accent, d.Initial)
	if d.Theme == "" {
		d.Theme = "dark"
	}
	if days := v["days_left"]; days != "" {
		if lang == "en" {
			d.DaysLeft = days + " d left"
		} else {
			d.DaysLeft = "осталось " + days + " дн."
		}
	}
	if u.TrafficLimitBytes != nil && *u.TrafficLimitBytes > 0 {
		d.Percent = int(min(100, 100*u.TrafficUsedBytes / *u.TrafficLimitBytes))
	}
	if p.ShowQR && subURL != "" {
		png, err := qrcode.Encode(subURL, qrcode.Medium, 512)
		if err != nil {
			return d, err
		}
		d.QR = base64.StdEncoding.EncodeToString(png)
	}
	first := true
	for _, a := range p.Apps {
		if !a.Enabled {
			continue
		}
		link := ""
		if subURL != "" || !strings.Contains(a.Link, "{") {
			link = strings.TrimSuffix(v.Expand(a.Link), "&outbound-dns=")
		}
		dlDef := string(safeWebURL(a.Download, false))
		dlIOS := string(safeWebURL(a.Downloads["ios"], false))
		dlAndroid := string(safeWebURL(a.Downloads["android"], false))
		dlWin := string(safeWebURL(a.Downloads["windows"], false))
		dlMac := string(safeWebURL(a.Downloads["macos"], false))
		dlLinux := string(safeWebURL(a.Downloads["linux"], false))
		hasDL := dlDef != "" || dlIOS != "" || dlAndroid != "" || dlWin != "" || dlMac != "" || dlLinux != ""
		note := localizeDefaultAppNote(a.Note, lang)
		pa := pageApp{
			ID:              a.ID,
			Name:            a.Name,
			Note:            note,
			Platforms:       strings.Join(a.Platforms, " "),
			Link:            safeURL(link),
			Download:        safeWebURL(a.DownloadForOS(""), false),
			DownloadDefault: dlDef,
			DownloadIOS:     dlIOS,
			DownloadAndroid: dlAndroid,
			DownloadWindows: dlWin,
			DownloadMacOS:   dlMac,
			DownloadLinux:   dlLinux,
			HasAnyDownload:  hasDL,
			Recommended:     first,
		}
		if pa.Download == "" && hasDL {
			for _, cand := range []string{dlIOS, dlAndroid, dlWin, dlMac, dlLinux} {
				if cand != "" {
					pa.Download = safeWebURL(cand, false)
					break
				}
			}
		}
		d.Apps = append(d.Apps, pa)
		first = false
	}
	populateDerivedText(&d)
	return d, nil
}

func pageTextFor(lang string) PageText {
	if lang == "en" {
		return pageTextEN
	}
	return pageTextRU
}

func localizeDefaultAppNote(note, lang string) string {
	if lang == "en" && note == defaultKeqDroidNoteRU {
		return defaultKeqDroidNoteEN
	}
	if lang != "en" && note == defaultKeqDroidNoteEN {
		return defaultKeqDroidNoteRU
	}
	return note
}

func appSupportsOS(platforms, os string) bool {
	ps := strings.TrimSpace(platforms)
	if ps == "" {
		return true
	}
	for _, p := range strings.Fields(ps) {
		if p == os {
			return true
		}
	}
	return false
}

// ApplyDetectedOS pre-selects the visitor's OS tab, badge, per-OS download URLs and matching apps in server-rendered HTML.
func ApplyDetectedOS(d *PageData, detected string) {
	if _, ok := osDisplayNames[detected]; ok {
		d.DetectedOS = detected
		d.DetectedOSName = osDisplayNames[detected]
		d.ActiveOS = detected
		d.ActiveOSName = osDisplayNames[detected]
	} else {
		d.DetectedOS = ""
		d.DetectedOSName = ""
		d.ActiveOS = "ios"
		d.ActiveOSName = osDisplayNames["ios"]
	}
	d.MobileQRCollapsed = detected == "ios" || detected == "android"
	shown := 0
	recCopyOnly := false
	for i := range d.Apps {
		ok := appSupportsOS(d.Apps[i].Platforms, d.ActiveOS)
		d.Apps[i].Hidden = !ok
		d.Apps[i].Recommended = ok && shown == 0
		if ok {
			if dl := d.Apps[i].downloadForOS(d.ActiveOS); dl != "" {
				d.Apps[i].Download = dl
			}
			if shown == 0 && d.Apps[i].Link == "" {
				recCopyOnly = true
			}
			shown++
		}
	}
	if shown == 0 {
		for i := range d.Apps {
			d.Apps[i].Hidden = false
			d.Apps[i].Recommended = i == 0
			if dl := d.Apps[i].downloadForOS(d.ActiveOS); dl != "" {
				d.Apps[i].Download = dl
			}
			if i == 0 && d.Apps[i].Link == "" {
				recCopyOnly = true
			}
		}
	}
	d.ActiveOSCopyOnly = recCopyOnly
}

// detectDeviceApp extracts a human-friendly VPN client name from a stored device User-Agent.
func detectDeviceApp(ua string) string {
	s := strings.TrimSpace(ua)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	switch {
	case strings.Contains(low, "keqdroid") || strings.Contains(low, "keqdis"):
		return "KeqDroid"
	case strings.Contains(low, "keqwrt"):
		return "keqwrt"
	case strings.Contains(low, "happ"):
		return "Happ"
	case strings.Contains(low, "v2raytun"):
		return "v2RayTun"
	case strings.Contains(low, "hiddify"):
		return "Hiddify"
	case strings.Contains(low, "streisand"):
		return "Streisand"
	case strings.Contains(low, "shadowrocket"):
		return "Shadowrocket"
	case strings.Contains(low, "karing"):
		return "Karing"
	case strings.Contains(low, "flclashx"):
		return "FlClashX"
	case strings.Contains(low, "flclash"):
		return "FlClash"
	case strings.Contains(low, "clash-verge") || strings.Contains(low, "clash verge"):
		return "Clash Verge"
	case strings.Contains(low, "koala"):
		return "Koala Clash"
	case strings.Contains(low, "stash"):
		return "Stash"
	case strings.Contains(low, "clash") || strings.Contains(low, "mihomo"):
		return "Clash / Mihomo"
	case strings.Contains(low, "v2rayng"):
		return "v2rayNG"
	case strings.Contains(low, "v2rayn"):
		return "v2rayN"
	case strings.Contains(low, "nekobox"):
		return "NekoBox"
	case strings.Contains(low, "nekoray"):
		return "NekoRay"
	case strings.Contains(low, "incy"):
		return "INCY"
	case strings.Contains(low, "v2box"):
		return "V2Box"
	case strings.Contains(low, "foxray"):
		return "FoXray"
	case singBoxCore.MatchString(s):
		return "sing-box"
	}
	if strings.Contains(low, "mozilla") {
		return ""
	}
	if name, _, ok := strings.Cut(s, "/"); ok {
		name = strings.TrimSpace(name)
		if len(name) >= 2 && len(name) <= 24 && !strings.ContainsAny(name, " \t<>\"'") {
			return name
		}
	}
	return ""
}

// PopulatePageExtras attaches HWID devices and daily traffic chart data to PageData.
func PopulatePageExtras(d *PageData, devices []*store.Device, deviceLimit int, hwidOff bool, daily []service.DayTraffic, actionBase string, now time.Time) {
	lang := d.Lang
	if lang != "en" {
		lang = "ru"
	}
	d.HWIDOff = hwidOff
	d.DeviceLimit = deviceLimit
	d.DeviceActionBase = actionBase
	d.ShowDevices = !d.devicesDisabled && (!hwidOff || len(devices) > 0)
	d.DeviceLimitFull = !hwidOff && deviceLimit > 0 && len(devices) >= deviceLimit
	d.Devices = make([]pageDevice, 0, len(devices))
	for _, dev := range devices {
		title := strings.TrimSpace(dev.Model)
		if title == "" {
			title = strings.TrimSpace(dev.Platform)
		}
		if title == "" {
			if lang == "en" {
				title = "Device"
			} else {
				title = "Устройство"
			}
		}
		var meta []string
		if dev.Platform != "" && dev.Platform != title {
			meta = append(meta, strings.TrimSpace(dev.Platform+" "+dev.OSVersion))
		} else if dev.OSVersion != "" {
			meta = append(meta, dev.OSVersion)
		}
		var shortID string
		if dev.HWID != "" {
			short := dev.HWID
			if len(short) > 10 {
				short = short[:10] + "…"
			}
			shortID = "ID " + short
		}
		d.Devices = append(d.Devices, pageDevice{
			ID:       dev.ID,
			Title:    title,
			App:      detectDeviceApp(dev.UserAgent),
			Meta:     strings.Join(meta, " · "),
			HWID:     shortID,
			LastSeen: formatAgoLang(dev.LastSeen, now, lang),
		})
	}
	populateDerivedText(d)

	if len(daily) == 0 {
		return
	}
	var maxTotal int64
	for _, row := range daily {
		if tot := row.Up + row.Down; tot > maxTotal {
			maxTotal = tot
		}
	}
	d.ChartHasData = maxTotal > 0
	if maxTotal > 0 {
		d.ChartMax = humanLang(maxTotal, lang)
	}
	d.Daily = make([]pageDay, 0, len(daily))
	for _, row := range daily {
		tm := time.Unix(row.Day, 0).UTC()
		tot := row.Up + row.Down
		downPct, upPct := 0, 0
		if maxTotal > 0 && tot > 0 {
			downPct = int(row.Down * 100 / maxTotal)
			upPct = int(row.Up * 100 / maxTotal)
			if row.Down > 0 && downPct < 4 {
				downPct = 4
			}
			if row.Up > 0 && upPct < 3 {
				upPct = 3
			}
			if downPct+upPct > 100 {
				downPct = 100 - upPct
			}
		}
		d.Daily = append(d.Daily, pageDay{
			Date:       tm.Format("02.01"),
			Label:      tm.Format("02"),
			DownPct:    downPct,
			UpPct:      upPct,
			HumanDown:  humanLang(row.Down, lang),
			HumanUp:    humanLang(row.Up, lang),
			HumanTotal: humanLang(tot, lang),
		})
	}
}

// PopulatePagePolicy attaches HWID auto-cleanup and concurrent IP limit info for the devices hint.
func PopulatePagePolicy(d *PageData, inactiveDays, ipLimit int) {
	d.HWIDInactiveDays = max(0, inactiveDays)
	d.IPLimit = max(0, ipLimit)
	populateDerivedText(d)
}

// PopulatePageLocations sets safe display names (remarks only) of available locations.
func PopulatePageLocations(d *PageData, locations []string) {
	seen := make(map[string]bool, len(locations))
	out := make([]string, 0, len(locations))
	for _, loc := range locations {
		loc = strings.TrimSpace(loc)
		if loc == "" || seen[loc] {
			continue
		}
		seen[loc] = true
		out = append(out, loc)
	}
	d.Locations = out
}

// ApplyLangSwitchURLs fills RU/EN query links preserving all other query parameters from r.
func ApplyLangSwitchURLs(d *PageData, r *http.Request) {
	qRU := url.Values{}
	qEN := url.Values{}
	if r != nil && r.URL != nil {
		for k, vals := range r.URL.Query() {
			for _, v := range vals {
				qRU.Add(k, v)
				qEN.Add(k, v)
			}
		}
	}
	qRU.Set("lang", "ru")
	qEN.Set("lang", "en")
	d.LangURLRU = "?" + qRU.Encode()
	d.LangURLEN = "?" + qEN.Encode()
}

func formatAgoLang(ts int64, now time.Time, lang string) string {
	if ts <= 0 {
		return ""
	}
	diff := now.Sub(time.Unix(ts, 0))
	if lang == "en" {
		if diff < time.Minute {
			return "just now"
		}
		if diff < time.Hour {
			return fmt.Sprintf("%d min ago", int(diff.Minutes()))
		}
		if diff < 24*time.Hour {
			return fmt.Sprintf("%d h ago", int(diff.Hours()))
		}
		return fmt.Sprintf("%d d ago", int(diff.Hours()/24))
	}
	if diff < time.Minute {
		return "только что"
	}
	if diff < time.Hour {
		return fmt.Sprintf("%d мин назад", int(diff.Minutes()))
	}
	if diff < 24*time.Hour {
		return fmt.Sprintf("%d ч назад", int(diff.Hours()))
	}
	return fmt.Sprintf("%d дн назад", int(diff.Hours()/24))
}

func accentRe(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	for _, c := range s[1:] {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

func populateDerivedText(d *PageData) {
	isEN := d.Lang == "en"

	// Traffic reset strategy note.
	switch d.ResetStrategy {
	case "day":
		if isEN {
			d.ResetNote = "Resets daily"
		} else {
			d.ResetNote = "Сброс каждый день"
		}
	case "week":
		if isEN {
			d.ResetNote = "Resets weekly"
		} else {
			d.ResetNote = "Сброс каждую неделю"
		}
	case "month":
		if isEN {
			d.ResetNote = "Resets monthly"
		} else {
			d.ResetNote = "Сброс каждый месяц"
		}
	default:
		d.ResetNote = ""
	}

	// Inactive status banner.
	if !d.Active {
		code := d.StatusCode
		if code == "" {
			switch strings.ToLower(d.Status) {
			case "истекла", "expired":
				code = store.StatusExpired
			case "трафик исчерпан", "исчерпан трафик", "traffic limit":
				code = store.StatusLimited
			case "отключена", "disabled":
				code = store.StatusDisabled
			}
		}
		switch code {
		case store.StatusExpired:
			if isEN {
				d.InactiveTitle = "Subscription expired"
				d.InactiveText = "Your subscription has expired. Renew it to restore access."
			} else {
				d.InactiveTitle = "Подписка истекла"
				d.InactiveText = "Срок действия подписки закончился. Продлите её, чтобы снова подключиться."
			}
		case store.StatusLimited:
			if isEN {
				d.InactiveTitle = "Traffic limit reached"
				d.InactiveText = "Your traffic allowance for the current period has been used up."
			} else {
				d.InactiveTitle = "Трафик исчерпан"
				d.InactiveText = "Лимит трафика за текущий период израсходован."
			}
		case store.StatusDisabled:
			if isEN {
				d.InactiveTitle = "Subscription disabled"
				d.InactiveText = "Access for this subscription has been suspended."
			} else {
				d.InactiveTitle = "Подписка отключена"
				d.InactiveText = "Доступ по этой подписке приостановлен."
			}
		default:
			if isEN {
				d.InactiveTitle = "Subscription inactive"
				d.InactiveText = "Please contact support to restore access."
			} else {
				d.InactiveTitle = "Подписка неактивна"
				d.InactiveText = "Обратитесь в поддержку для восстановления доступа."
			}
		}
	} else {
		d.InactiveTitle = ""
		d.InactiveText = ""
	}

	// Device limit full banner.
	d.DeviceLimitFull = !d.HWIDOff && d.DeviceLimit > 0 && len(d.Devices) >= d.DeviceLimit
	if d.DeviceLimitFull {
		if isEN {
			d.DeviceFullTitle = fmt.Sprintf("Device limit reached (%d of %d)", len(d.Devices), d.DeviceLimit)
			d.DeviceFullText = "Remove an old device in the Devices section to connect a new one."
		} else {
			d.DeviceFullTitle = fmt.Sprintf("Достигнут лимит устройств (%d из %d)", len(d.Devices), d.DeviceLimit)
			d.DeviceFullText = "Удалите старое устройство в разделе «Устройства», чтобы подключить новое."
		}
	} else {
		d.DeviceFullTitle = ""
		d.DeviceFullText = ""
	}

	// Devices explanation note.
	var parts []string
	if !d.HWIDOff {
		if isEN {
			parts = append(parts, "Remove an unused device to free up a slot.")
			if d.HWIDInactiveDays > 0 {
				parts = append(parts, fmt.Sprintf("Inactive devices are cleared automatically after %d d.", d.HWIDInactiveDays))
			}
		} else {
			parts = append(parts, "Удалите неиспользуемое устройство, чтобы освободить слот.")
			if d.HWIDInactiveDays > 0 {
				parts = append(parts, fmt.Sprintf("Неактивные устройства удаляются автоматически через %d дн.", d.HWIDInactiveDays))
			}
		}
	}
	if d.IPLimit > 0 {
		if isEN {
			parts = append(parts, fmt.Sprintf("Up to %d simultaneous IP addresses allowed.", d.IPLimit))
		} else {
			parts = append(parts, fmt.Sprintf("Одновременно допускается до %d IP-адресов.", d.IPLimit))
		}
	}
	d.DeviceNote = strings.Join(parts, " ")
}

// ApplyPageLang switches page labels and generated status/unit text to lang ("en" or "ru").
func ApplyPageLang(d *PageData, lang string) {
	if lang != "en" {
		lang = "ru"
	}
	d.Lang = lang
	d.T = pageTextFor(lang)

	if d.src != nil {
		v := UserVarsLang(&d.src.user, d.src.subURL, d.src.basics, d.src.now, lang)
		if h := strings.TrimSpace(v.Expand(d.src.page.Heading)); h != "" {
			d.Heading = h
		} else {
			d.Heading = d.src.basics.Title
		}
		d.Description = v.Expand(d.src.page.Description)
		d.Instructions = v.Expand(d.src.page.Instructions)
		d.Footer = v.Expand(d.src.page.Footer)
		d.Status = v["status"]
		d.Used = v["used"]
		d.Limit = v["limit"]
		d.Expire = v["expire_date"]
		if days := v["days_left"]; days != "" {
			if lang == "en" {
				d.DaysLeft = days + " d left"
			} else {
				d.DaysLeft = "осталось " + days + " дн."
			}
		} else {
			d.DaysLeft = ""
		}
	} else if lang == "en" {
		switch d.Status {
		case "активна":
			d.Status = "active"
		case "отключена":
			d.Status = "disabled"
		case "трафик исчерпан", "исчерпан трафик":
			d.Status = "traffic limit"
		case "истекла":
			d.Status = "expired"
		}
		if d.Limit == "безлимит" {
			d.Limit = "unlimited"
		}
		if d.Expire == "бессрочно" {
			d.Expire = "unlimited"
		}
		if strings.HasPrefix(d.DaysLeft, "осталось ") && strings.HasSuffix(d.DaysLeft, " дн.") {
			n := strings.TrimSuffix(strings.TrimPrefix(d.DaysLeft, "осталось "), " дн.")
			d.DaysLeft = n + " d left"
		}
	}

	for i := range d.Apps {
		d.Apps[i].Note = localizeDefaultAppNote(d.Apps[i].Note, lang)
	}

	if lang == "en" {
		enUnits := func(s string) string {
			s = strings.ReplaceAll(s, " ТБ", " TB")
			s = strings.ReplaceAll(s, " ГБ", " GB")
			s = strings.ReplaceAll(s, " МБ", " MB")
			s = strings.ReplaceAll(s, " КБ", " KB")
			return s
		}
		d.Used = enUnits(d.Used)
		d.Limit = enUnits(d.Limit)
		d.ChartMax = enUnits(d.ChartMax)
		for i := range d.Daily {
			d.Daily[i].HumanDown = enUnits(d.Daily[i].HumanDown)
			d.Daily[i].HumanUp = enUnits(d.Daily[i].HumanUp)
			d.Daily[i].HumanTotal = enUnits(d.Daily[i].HumanTotal)
		}
		for i := range d.Devices {
			if d.Devices[i].Title == "Устройство" {
				d.Devices[i].Title = "Device"
			}
			ls := d.Devices[i].LastSeen
			switch {
			case ls == "только что":
				d.Devices[i].LastSeen = "just now"
			case strings.HasSuffix(ls, " мин назад"):
				d.Devices[i].LastSeen = strings.TrimSuffix(ls, " мин назад") + " min ago"
			case strings.HasSuffix(ls, " ч назад"):
				d.Devices[i].LastSeen = strings.TrimSuffix(ls, " ч назад") + " h ago"
			case strings.HasSuffix(ls, " дн назад"):
				d.Devices[i].LastSeen = strings.TrimSuffix(ls, " дн назад") + " d ago"
			}
		}
	}
	populateDerivedText(d)
}

type pageClientConfig struct {
	DetectedOS string            `json:"detectedOS,omitempty"`
	Labels     map[string]string `json:"labels"`
}

// RenderPage writes the page.
func RenderPage(w io.Writer, d PageData) error {
	if d.Lang == "" {
		d.Lang = "ru"
	}
	if d.T.Traffic == "" {
		d.T = pageTextFor(d.Lang)
	}
	if d.LangURLRU == "" {
		d.LangURLRU = "?lang=ru"
	}
	if d.LangURLEN == "" {
		d.LangURLEN = "?lang=en"
	}
	if d.FaviconURL == "" {
		d.FaviconURL = buildFaviconURL(string(d.Accent), d.Initial)
	}
	if d.ActiveOS == "" {
		ApplyDetectedOS(&d, d.DetectedOS)
	}
	populateDerivedText(&d)
	cfgBytes, _ := json.Marshal(pageClientConfig{
		DetectedOS: d.DetectedOS,
		Labels: map[string]string{
			"copy":        d.T.Copy,
			"copied":      d.T.Copied,
			"copyLink":    d.T.CopyLink,
			"yourOS":      d.T.YourOS,
			"howOn":       d.T.HowToConnectOn,
			"step2":       d.T.Step2,
			"step2Copy":   d.T.Step2Copy,
			"appFallback": d.T.AppFallbackHint,
			"del":         d.T.Delete,
			"sure":        d.T.Sure,
			"err":         d.T.Error,
			"noDev":       d.T.NoLinkedDevices,
		},
	})
	// Escape "</" so JSON inside <script type="application/json"> can never close the tag.
	safeJSON := strings.ReplaceAll(string(cfgBytes), "</", `<\/`)
	d.ConfigJSON = template.JS(safeJSON) // #nosec G203 -- JSON marshaled and "</" escaped for <script type="application/json">
	return pageTmpl.Execute(w, d)
}

const csrfHeader = "X-Vynel"

func (h *Handler) handleDeviceDelete(ctx context.Context, w http.ResponseWriter, r *http.Request, u *store.User, explicit string) {
	rest, ok := strings.CutPrefix(explicit, "devices/")
	if !ok {
		h.notFound(ctx, w)
		return
	}
	idStr, ok := strings.CutSuffix(rest, "/delete")
	if !ok {
		h.notFound(ctx, w)
		return
	}
	devID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || devID <= 0 {
		h.notFound(ctx, w)
		return
	}
	if r.Header.Get(csrfHeader) != "1" {
		http.Error(w, "missing "+csrfHeader+" header", http.StatusForbidden)
		return
	}
	if err := h.svc.DeleteDevice(ctx, service.Actor{Kind: "user", ID: u.Username}, u.ID, devID); err != nil {
		http.Error(w, "delete failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// trustedFallbackURL builds a subscription link from r.Host only when it matches the panel's
// configured web.domain, refusing unvalidated Host headers when sub.domain is not set.
func (h *Handler) trustedFallbackURL(ctx context.Context, r *http.Request, subPath string) string {
	webDom, _ := h.svc.Setting(ctx, service.SettingWebDomain, "")
	webDom = strings.ToLower(strings.TrimSpace(webDom))
	if webDom == "" || r.Host == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		host, port = r.Host, ""
	}
	if !strings.EqualFold(host, webDom) {
		return ""
	}
	if port != "" {
		if p, perr := strconv.Atoi(port); perr != nil || p < 1 || p > 65535 {
			return ""
		}
		if port != "443" {
			webDom = net.JoinHostPort(webDom, port)
		}
	}
	return "https://" + webDom + subPath
}

func requestPageLang(r *http.Request) string {
	if r != nil && r.URL != nil {
		if q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("lang"))); q == "ru" || q == "en" {
			return q
		}
	}
	return i18n.FromRequest(r)
}

func (h *Handler) page(ctx context.Context, w http.ResponseWriter, r *http.Request, u *store.User) {
	subPath := h.svc.SubPrefix(ctx) + u.SubToken
	subURL, err := h.svc.SubscriptionURL(ctx, u)
	if err != nil {
		subURL = h.trustedFallbackURL(ctx, r, subPath)
	}
	p, err := h.svc.SubPage(ctx)
	if err != nil {
		h.log.Warn("subscription page config", "err", err)
	}
	lang := requestPageLang(r)
	now := time.Now()
	d, err := BuildPageLang(u, subURL, h.svc.SubBasicsGet(ctx), p, now, lang)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	devs, _ := h.svc.Devices(ctx, u.ID)
	daily, _ := h.svc.TrafficByDay(ctx, u.ID, 14)
	hwidEnabled, _ := h.svc.Setting(ctx, service.SettingHWIDEnabled, "true")
	hwidOff := hwidEnabled != "true" || u.HWIDOff
	limit := 0
	if u.HWIDLimit != nil {
		limit = int(*u.HWIDLimit)
	} else if v, _ := h.svc.Setting(ctx, service.SettingHWIDLimit, "0"); v != "" {
		limit, _ = strconv.Atoi(v)
	}
	PopulatePageExtras(&d, devs, limit, hwidOff, daily, subPath+"/devices/", now)
	PopulatePagePolicy(&d, h.svc.HWIDInactiveDays(ctx), h.svc.IPLimitOf(ctx, u))
	if p.ShowLocationsEnabled() && u.Status == store.StatusActive {
		if hosts, herr := h.svc.CurrentHosts(ctx, u); herr == nil {
			locs := make([]string, 0, len(hosts))
			for _, host := range hosts {
				if host.Hidden {
					continue
				}
				if rmk := strings.TrimSpace(host.Remark); rmk != "" {
					locs = append(locs, rmk)
				}
			}
			PopulatePageLocations(&d, locs)
		}
	}
	ApplyPageLang(&d, lang)
	ApplyDetectedOS(&d, DetectClientOS(r))
	ApplyLangSwitchURLs(&d, r)
	d.ScriptURL = subPath + "/page.js"

	hdr := w.Header()
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	if hdr.Get("X-Content-Type-Options") == "" {
		hdr.Set("X-Content-Type-Options", "nosniff")
	}
	if hdr.Get("Referrer-Policy") == "" {
		hdr.Set("Referrer-Policy", "no-referrer")
	}
	if hdr.Get("X-Frame-Options") == "" {
		hdr.Set("X-Frame-Options", "DENY")
	}
	if hdr.Get("Content-Security-Policy") == "" {
		imgSrc := "data:"
		if d.LogoURL != "" {
			imgSrc = "data: https:"
		}
		hdr.Set("Content-Security-Policy", "default-src 'none'; img-src "+imgSrc+"; style-src 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'")
	}
	hdr.Set("Accept-CH", "Sec-CH-UA-Platform")
	hdr.Set("Vary", "User-Agent, Sec-CH-UA-Platform, Accept, Accept-Language")
	_ = RenderPage(w, d)
}

func human(b int64) string {
	switch {
	case b >= 1<<40:
		return fmt.Sprintf("%.1f ТБ", float64(b)/(1<<40))
	case b >= 1<<30:
		return fmt.Sprintf("%.1f ГБ", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0f МБ", float64(b)/(1<<20))
	}
	return fmt.Sprintf("%d КБ", b>>10)
}

func humanLang(b int64, lang string) string {
	if lang != "en" {
		return human(b)
	}
	switch {
	case b >= 1<<40:
		return fmt.Sprintf("%.1f TB", float64(b)/(1<<40))
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(b)/(1<<20))
	}
	return fmt.Sprintf("%d KB", b>>10)
}
