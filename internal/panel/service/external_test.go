package service

import (
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

type externalTestTransport func(*http.Request) (*http.Response, error)

func (f externalTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestExternalRefreshKeepsLastGoodCopyOnDNSFailure(t *testing.T) {
	f := newFixture(t)
	db := f.s.Store().DB
	source := &store.ExternalSub{Name: "source", Enabled: true, URL: "https://source.example.test/sub"}
	must0(t, store.CreateExternalSub(f.ctx, db, source))
	first := "vless://synthetic@first.example.test:443#First"
	next := "vless://synthetic@next.example.test:443#Next"
	reply := first
	oldClient := externalClient
	t.Cleanup(func() { externalClient = oldClient })
	externalClient = &http.Client{Transport: externalTestTransport(func(*http.Request) (*http.Response, error) {
		if reply == "" {
			return nil, &net.DNSError{Err: "no such host", Name: "source.example.test"}
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})}
	must0(t, f.s.RefreshExternalSub(f.ctx, source.ID))
	loaded := must(store.GetExternalSub(f.ctx, db, source.ID))
	if loaded.FetchedAt == nil || loaded.Links != first {
		t.Fatal("first copy was not stored")
	}
	f.now = f.now.Add(time.Minute)
	reply = ""
	if err := f.s.RefreshExternalSub(f.ctx, source.ID); err == nil {
		t.Fatal("DNS failure was not reported")
	}
	failed := must(store.GetExternalSub(f.ctx, db, source.ID))
	if failed.Links != first || failed.FetchedAt == nil || *failed.FetchedAt != *loaded.FetchedAt ||
		!strings.Contains(failed.Error, "no such host") {
		t.Fatalf("unexpected failed refresh state: %+v", failed)
	}
	reply = next
	must0(t, f.s.RefreshExternalSub(f.ctx, source.ID))
	restored := must(store.GetExternalSub(f.ctx, db, source.ID))
	if restored.Links != next || restored.FetchedAt == nil || *restored.FetchedAt <= *loaded.FetchedAt || restored.Error != "" {
		t.Fatalf("unexpected recovered refresh state: %+v", restored)
	}
}

func TestExternalLinkRoundTripPreservesTransportOptions(t *testing.T) {
	for _, raw := range []string{
		"vless://synthetic@source.example.test:443?security=tls&fm=%7B%22tcp%22%3A%5B%5D%7D#Mask",
		"hysteria2://synthetic@source.example.test:443?insecure=true#Explicit",
		"hy2://synthetic@source.example.test:443?insecure=TRUE#Explicit",
		"hy2://synthetic@source.example.test:443?insecure=1#Explicit",
		"vless://synthetic@source.example.test:443?security=tls&allow_insecure=1#AllowInsecure",
		"vless://synthetic@source.example.test:443?security=tls&skip-cert-verify=true#SkipVerify",
		"vless://synthetic@source.example.test:443?security=tls&pcs=cert&vcn=verify.example.test#Pinned",
		"vless://synthetic@source.example.test:443?security=tls&pinSHA256=deadbeef#Pin",
		"vless://synthetic@source.example.test:443?security=tls&ech=config#ECH",
		"vless://synthetic@source.example.test:443?security=tls&disable_sni=1#NoSNI",
		"hy2://synthetic@source.example.test:443?sni=hy2.example.test&mport=20000-20010#Hopping",
		"hy2://synthetic@source.example.test:443?sni=hy2.example.test&ports=20000-20010#Ports",
		"hy2://synthetic@source.example.test:443?sni=hy2.example.test&obfs=salamander&obfs-password=secret#Obfs",
		"vless://synthetic@source.example.test:443?security=tls&sni=a.example.test&sni=b.example.test#DupKey",
	} {
		h := ParseLinks(raw)[0]
		if got := HostLink(h, h.UUID); got != raw {
			t.Errorf("link changed from %s to %s", raw, got)
		}
		if h.Raw != raw {
			t.Errorf("unsupported typed options were not kept as a raw link: %s", raw)
		}
	}
	for _, field := range []string{"allow_insecure", "allowinsecure", "skip-cert-verify", "pinnedPeerCertSha256", "echConfigList", "finalmask"} {
		raw := "vless://synthetic@source.example.test:443?security=tls&" + field + "=test"
		if got := ParseLinks(raw)[0]; got.Raw != raw {
			t.Errorf("unsupported %s was lost", field)
		}
	}
	for _, extra := range []string{
		`{"downloadSettings":{"tlsSettings":{"pinnedPeerCertSha256":"test"}}}`,
		`{"downloadSettings":{"realitySettings":{"mldsa65Verify":"test"}}}`,
		`{"downloadSettings":{"finalmask":{"udp":[]}}}`,
	} {
		raw := "vless://synthetic@source.example.test:443?type=xhttp&security=tls&extra=" + url.QueryEscape(extra)
		if got := ParseLinks(raw)[0]; got.Raw != raw {
			t.Errorf("unsupported XHTTP download options were lost: %s", extra)
		}
	}
	h := ParseLinks("hy2://a%40b@source.example.test:443?insecure=false#Verified")[0]
	link := must(url.Parse(HostLink(h, h.UUID)))
	if h.Raw != "" || link.User.Username() != "a@b" || link.Query().Get("insecure") != "0" {
		t.Fatalf("verified link changed semantics: %s", link)
	}

	vless := ParseLinks("vless://synthetic@source.example.test:443?type=tcp&path=/&security=reality&pbk=pubKey123&sni=reality.example.test&fp=chrome&alpn=h2,http/1.1&packetEncoding=xudp#3xui")[0]
	if vless.Raw != "" || vless.Protocol != "vless" || vless.Network != "tcp" || vless.Security != "reality" ||
		vless.PublicKey != "pubKey123" || vless.SNI != "reality.example.test" {
		t.Fatalf("harmless VLESS options forced link into Raw: %+v", vless)
	}
	hy2 := ParseLinks("hy2://synthetic@source.example.test:443?sni=hy2.example.test&upmbps=100&downmbps=100&peer=hy2.example.test&insecure=FALSE#Hy2")[0]
	if hy2.Raw != "" || hy2.Protocol != "hysteria" || hy2.SNI != "hy2.example.test" {
		t.Fatalf("harmless Hysteria2 options forced link into Raw: %+v", hy2)
	}
}

func TestExternalManualFetchSupersedesRunningBackgroundAttempt(t *testing.T) {
	f := newFixture(t)
	db := f.s.Store().DB
	source := &store.ExternalSub{Name: "source", Enabled: true, URL: "https://source.example.test/sub"}
	must0(t, store.CreateExternalSub(f.ctx, db, source))
	const old = "vless://synthetic@old.example.test:443#Old"
	const next = "vless://synthetic@next.example.test:443#Next"
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	defer finish()
	client := externalClient
	t.Cleanup(func() { externalClient = client })
	externalClient = &http.Client{Transport: externalTestTransport(func(*http.Request) (*http.Response, error) {
		link := next
		if calls.Add(1) == 1 {
			close(started)
			<-release
			link = old
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(link))}, nil
	})}
	done := make(chan error, 1)
	go func() { done <- f.s.refreshExternal(f.ctx, source.ID, 2) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background fetch did not start")
	}
	must0(t, f.s.RefreshExternalSub(f.ctx, source.ID))
	finish()
	must0(t, <-done)
	got := must(store.GetExternalSub(f.ctx, db, source.ID))
	if got.Links != next || got.Error != "" {
		t.Fatal("late fetch overwrote the latest successful fetch")
	}
}

func TestExternalRetryAfterFailedSourceChangeUsesAttemptTime(t *testing.T) {
	f := newFixture(t)
	db := f.s.Store().DB
	source := &store.ExternalSub{Name: "source", Enabled: true, URL: "https://old.example.test/sub"}
	must0(t, store.CreateExternalSub(f.ctx, db, source))
	f.now = f.now.Add(time.Hour)
	source.URL = "https://new.example.test/sub"
	must0(t, store.UpdateExternalSub(f.ctx, db, source))
	client := externalClient
	t.Cleanup(func() { externalClient = client })
	externalClient = &http.Client{Transport: externalTestTransport(func(*http.Request) (*http.Response, error) {
		return nil, &net.DNSError{Err: "synthetic failure"}
	})}
	if err := f.s.RefreshExternalSub(f.ctx, source.ID); err == nil {
		t.Fatal("expected fetch failure")
	}
	got := must(store.GetExternalSub(f.ctx, db, source.ID))
	for _, interval := range []time.Duration{ExternalRefreshEvery, externalOnRequest} {
		if due := externalFetchDue(got, interval); !due.Equal(f.now.Add(externalRetry)) {
			t.Fatalf("retry due at %v, want %v", due, f.now.Add(externalRetry))
		}
	}
	f.s.refreshDueExternals(f.ctx)
	if !f.s.externalBusy.TryLock() {
		t.Fatal("failed source was immediately retried")
	}
	f.s.externalBusy.Unlock()
}
