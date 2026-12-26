package service

import (
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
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
		"vless://synthetic@source.example.test:443?security=tls&pcs=cert&vcn=verify.example.test#Pinned",
	} {
		h := ParseLinks(raw)[0]
		if got := HostLink(h, h.UUID); got != raw {
			t.Errorf("link changed from %s to %s", raw, got)
		}
		if h.Raw != raw {
			t.Errorf("unsupported typed options were not kept as a raw link: %s", raw)
		}
	}
	h := ParseLinks("hy2://a%40b@source.example.test:443?insecure=false#Verified")[0]
	link := must(url.Parse(HostLink(h, h.UUID)))
	if h.Raw != "" || link.User.Username() != "a@b" || link.Query().Get("insecure") != "0" {
		t.Fatalf("verified link changed semantics: %s", link)
	}
}
