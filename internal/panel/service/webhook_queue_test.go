package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestWebhookBacklogDoesNotStarveOtherWebhooks(t *testing.T) {
	f := newFixture(t)
	started := make(chan struct{})
	received := make(chan struct{}, 1)
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
		default:
			close(started)
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case received <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer fast.Close()
	for _, fixture := range []struct {
		name, url string
		count     int
	}{{"slow", slow.URL, 201}, {"fast", fast.URL, 1}} {
		hook, err := f.s.CreateWebhook(f.ctx, ActorCLI, WebhookInput{
			Name: fixture.name, URL: fixture.url, Enabled: true, AllowPrivate: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		for range fixture.count {
			if err := store.AddDelivery(f.ctx, f.s.st.DB, &store.Delivery{
				WebhookID: hook.ID, Type: "user.created", Body: "{}",
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = f.s.RunWebhooks(ctx)
	}()
	defer func() {
		cancel()
		close(release)
		<-done
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("slow webhook never started")
	}
	select {
	case <-received:
	case <-time.After(2500 * time.Millisecond):
		t.Fatal("healthy webhook starved behind the oldest 200 entries of a busy webhook")
	}
}

func TestNodeOnlineEventRetriedAfterTransientStoreError(t *testing.T) {
	f := newFixture(t)
	node, _, err := f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl"})
	if err != nil {
		t.Fatal(err)
	}
	up := false
	f.s.NodeConnected = func(id int64) bool { return id == node.ID && up }
	f.s.pollNodes(f.ctx)

	_, err = f.s.st.DB.ExecContext(f.ctx, "CREATE TEMP TRIGGER fail_online BEFORE INSERT ON api_events WHEN NEW.type='node.online' BEGIN SELECT RAISE(ABORT, 'temporary failure'); END")
	if err != nil {
		t.Fatal(err)
	}
	up = true
	f.s.pollNodes(f.ctx)
	f.s.pollNodes(f.ctx)
	if _, err := f.s.st.DB.ExecContext(f.ctx, "DROP TRIGGER fail_online"); err != nil {
		t.Fatal(err)
	}
	f.s.pollNodes(f.ctx)
	f.s.pollNodes(f.ctx)
	events, err := store.ListAPIEvents(f.ctx, f.s.st.DB, 0, []string{"node.online"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].EntityID != node.ID {
		t.Fatalf("recorded %d online events after recovery, want one", len(events))
	}
	up = false
	for range 3 {
		f.s.pollNodes(f.ctx)
	}
	offline := must(store.ListAPIEvents(f.ctx, f.s.st.DB, events[0].ID, []string{"node.offline"}, 10))
	if len(offline) != 1 {
		t.Fatalf("expected one offline event, got %v", offline)
	}
}

func TestManualWebhookRetrySurvivesOlderFailure(t *testing.T) {
	f := newFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
			w.WriteHeader(http.StatusNoContent)
		default:
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	w, err := f.s.CreateWebhook(f.ctx, ActorCLI, WebhookInput{Name: "retry", URL: server.URL, Enabled: true, AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	d := &store.Delivery{WebhookID: w.ID, Type: "user.created", Body: "{}"}
	if err := store.AddDelivery(f.ctx, f.s.st.DB, d); err != nil {
		t.Fatal(err)
	}
	id := d.ID
	done := make(chan struct{})
	go func() { defer close(done); _ = f.s.deliver(f.ctx, w, d, true) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		<-done
		t.Fatal("first attempt did not start")
	}
	ctx, cancel := context.WithTimeout(f.ctx, 2*time.Second)
	defer cancel()
	retry, err := f.s.RetryDelivery(ctx, w.ID, id)
	close(release)
	<-done
	if err != nil || retry.State != "ok" {
		t.Fatalf("manual retry did not succeed: %v", err)
	}
	current, err := store.GetDelivery(f.ctx, f.s.st.DB, id)
	if err != nil {
		t.Fatal(err)
	}
	if current.State != "ok" {
		t.Errorf("manual retry HTTP %d succeeded, older attempt changed delivery to %s HTTP %d", retry.Status, current.State, current.Status)
	}
}

func TestWebhookPingIsNotQueuedAndRequiresOwnership(t *testing.T) {
	f := newFixture(t)
	w := must(f.s.CreateWebhook(f.ctx, ActorCLI, WebhookInput{Name: "off", URL: "https://example.test/hook"}))
	ping := &store.Delivery{WebhookID: w.ID, Type: "ping", Body: "{}"}
	real := &store.Delivery{WebhookID: w.ID, Type: "user.created", Body: "{}"}
	for _, d := range []*store.Delivery{ping, real} {
		must0(t, store.AddDelivery(f.ctx, f.s.st.DB, d))
	}
	if due := must(store.DueDeliveries(f.ctx, f.s.st.DB, 10)); len(due) != 1 || due[0].ID != real.ID {
		t.Fatalf("ping blocked real event: %+v", due)
	}
	stale := *real
	must0(t, store.BeginDelivery(f.ctx, f.s.st.DB, real, 40, false))
	if err := store.BeginDelivery(f.ctx, f.s.st.DB, &stale, 40, false); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second automatic claim: %v", err)
	}
	must0(t, store.BeginDelivery(f.ctx, f.s.st.DB, &stale, 40, true))
	if stale.Revision <= real.Revision {
		t.Fatal("manual claim did not supersede automatic claim")
	}
}

func TestRunWebhooksPausedSkipsDeliveryAndPolling(t *testing.T) {
	f := newFixture(t)
	delivered := make(chan struct{}, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case delivered <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	hook := must(f.s.CreateWebhook(f.ctx, ActorCLI, WebhookInput{
		Name: "paused", URL: receiver.URL, Enabled: true, AllowPrivate: true,
	}))
	must0(t, store.AddDelivery(f.ctx, f.s.st.DB, &store.Delivery{
		WebhookID: hook.ID, Type: "user.created", Body: "{}",
	}))
	must0(t, f.s.SetWebhooksPaused(f.ctx, ActorCLI, true))
	if !f.s.WebhooksPaused(f.ctx) {
		t.Fatal("expected WebhooksPaused=true")
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = f.s.RunWebhooks(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	select {
	case <-delivered:
		t.Fatal("delivered webhook while webhooks.paused=true")
	case <-time.After(1300 * time.Millisecond):
	}
	if due := must(store.DueDeliveries(f.ctx, f.s.st.DB, 10)); len(due) != 1 {
		t.Fatalf("expected queued delivery to remain pending while paused, got %d", len(due))
	}

	must0(t, f.s.SetWebhooksPaused(f.ctx, ActorCLI, false))
	select {
	case <-delivered:
	case <-time.After(3 * time.Second):
		t.Fatal("queued delivery was not sent after resuming webhooks")
	}
}
