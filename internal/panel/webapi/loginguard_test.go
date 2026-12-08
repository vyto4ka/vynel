package webapi

import (
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestLoginGuardBlocks(t *testing.T) {
	g := newLoginGuard()
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return now }
	var blocked []string
	g.OnBlock = func(ip string, fails int, until time.Time) {
		blocked = append(blocked, ip)
		if fails != 5 {
			t.Errorf("fails %d", fails)
		}
	}
	fail := func(ip string) error {
		done, err := g.begin(ip)
		if err != nil {
			return err
		}
		done(false)
		return nil
	}
	for i := 0; i < 5; i++ {
		if err := fail("198.51.100.7"); err != nil {
			t.Fatalf("attempt %d refused: %v", i+1, err)
		}
	}
	var b *loginBlocked
	if err := fail("198.51.100.7"); !errors.As(err, &b) || b.wait != time.Minute {
		t.Fatalf("not blocked after 5 failures: %v", err)
	}
	if _, err := g.begin("203.0.113.9"); err != nil {
		t.Fatalf("another address is refused too: %v", err)
	}
	// The next block is twice as long.
	now = now.Add(61 * time.Second)
	for i := 0; i < 5; i++ {
		if err := fail("198.51.100.7"); err != nil {
			t.Fatalf("after the block, attempt %d refused: %v", i+1, err)
		}
	}
	if err := fail("198.51.100.7"); !errors.As(err, &b) || b.wait != 2*time.Minute {
		t.Fatalf("second block: %v", err)
	}
	if len(blocked) != 2 {
		t.Fatalf("OnBlock calls: %v", blocked)
	}
	// A success clears the address, strikes included.
	now = now.Add(3 * time.Minute)
	done, err := g.begin("198.51.100.7")
	if err != nil {
		t.Fatal(err)
	}
	done(true)
	if g.ips["198.51.100.7"] != nil {
		t.Fatal("success did not clear the address")
	}
	// Failures spread wider than the window never add up to a block.
	for i := 0; i < 12; i++ {
		now = now.Add(4 * time.Minute)
		if err := fail("192.0.2.50"); err != nil {
			t.Fatalf("slow failures blocked at %d: %v", i, err)
		}
	}
}

// A flood never queues: per-IP concurrency is capped so one address cannot grab the whole
// bcrypt pool, and lightweight magic/Telegram sign-ins still proceed when the bcrypt pool is full.
func TestLoginGuardBusy(t *testing.T) {
	g := newLoginGuard()
	d1, err := g.begin("192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	d2, err := g.begin("192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	// Third concurrent attempt from the same IP is refused even though global slots remain.
	if _, err := g.begin("192.0.2.1"); !errors.Is(err, errLoginBusy) {
		t.Fatalf("per-IP cap: %v", err)
	}
	d1(true)
	d2(true)

	// Fill the global bcrypt pool using distinct addresses.
	var dones []func(bool)
	for i := 0; i < cap(g.sem); i++ {
		done, err := g.begin("198.51.100." + itoa(int64(i+1)))
		if err != nil {
			t.Fatal(err)
		}
		dones = append(dones, done)
	}
	if _, err := g.begin("203.0.113.99"); !errors.Is(err, errLoginBusy) {
		t.Fatalf("full bcrypt pool: %v", err)
	}
	// Magic link / Telegram Mini App login is unaffected by a saturated bcrypt semaphore.
	fastDone, err := g.beginFast("203.0.113.50")
	if err != nil {
		t.Fatalf("beginFast blocked by bcrypt pool: %v", err)
	}
	fastDone(true)

	dones[0](true)
	if _, err := g.begin("203.0.113.99"); err != nil {
		t.Fatalf("a slot came back: %v", err)
	}
	for _, d := range dones[1:] {
		d(true)
	}
}

// One address guessing gets blocked (429 with Retry-After, even with the right password); the
// admin on another address signs in as usual.
func TestLoginBlockedPerAddress(t *testing.T) {
	c, _, pw := newServer(t)
	login := func(ip, password string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", c.base+"/api/login", strings.NewReader(`{"login":"boss","password":"`+password+`"}`))
		r.Header.Set(csrfHeader, "1")
		r.RemoteAddr = ip + ":40000"
		w := httptest.NewRecorder()
		c.srv.ServeHTTP(w, r)
		return w
	}
	for i := 0; i < 5; i++ {
		if w := login("198.51.100.7", "guess"); w.Code != 401 {
			t.Fatalf("guess %d: %d", i+1, w.Code)
		}
	}
	w := login("198.51.100.7", pw)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), "мин") {
		t.Fatalf("blocked address: %d %q %s", w.Code, w.Header().Get("Retry-After"), w.Body.String())
	}
	if w := login("203.0.113.9", pw); w.Code != 200 {
		t.Fatalf("admin elsewhere: %d %s", w.Code, w.Body.String())
	}
}

// Garbage one-time tokens from many addresses do not hold up a real sign-in (they used to
// sleep under a shared lock, about 0.7 s each, in a queue).
func TestLoginFloodDoesNotDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _, pw := newServer(t)
		var failures sync.WaitGroup
		for i := range 30 {
			failures.Go(func() {
				r := httptest.NewRequest("POST", c.base+"/api/login/magic", strings.NewReader(`{"token":"garbage"}`))
				r.Header.Set(csrfHeader, "1")
				r.RemoteAddr = "198.51.100." + itoa(int64(i)) + ":40000"
				w := httptest.NewRecorder()
				c.srv.ServeHTTP(w, r)
				if w.Code != 401 {
					t.Errorf("invalid token: status %d", w.Code)
				}
			})
		}
		// Let the requests reach their failure delays before the fake clock advances.
		synctest.Wait()
		start := time.Now()
		r := httptest.NewRequest("POST", c.base+"/api/login", strings.NewReader(`{"login":"boss","password":"`+pw+`"}`))
		r.Header.Set(csrfHeader, "1")
		w := httptest.NewRecorder()
		c.srv.ServeHTTP(w, r)
		if elapsed := time.Since(start); w.Code != 200 || elapsed > 2*time.Second {
			t.Errorf("sign-in during a flood: %d after %v", w.Code, elapsed)
		}
		failures.Wait()
	})
}

func TestLoginGuardEvictsOldestWithoutForgettingBans(t *testing.T) {
	g := newLoginGuard()
	g.maxIPs = 3
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return now }

	fail := func(ip string) error {
		done, err := g.begin(ip)
		if err != nil {
			return err
		}
		done(false)
		return nil
	}

	// 1. Block one IP first: it must never be evicted while its block is active.
	for i := 0; i < g.MaxFails; i++ {
		if err := fail("203.0.113.1"); err != nil {
			t.Fatalf("setup fail %d: %v", i+1, err)
		}
	}
	var b *loginBlocked
	if err := fail("203.0.113.1"); !errors.As(err, &b) {
		t.Fatalf("203.0.113.1 must be blocked, got %v", err)
	}

	// 2. Five distinct IPs each fail once (exceeding maxIPs = 3).
	for i := 1; i <= 5; i++ {
		now = now.Add(time.Second)
		if err := fail("198.51.100." + itoa(int64(i))); err != nil {
			t.Fatalf("probe %d: %v", i, err)
		}
	}

	// Active block on 203.0.113.1 is still enforced.
	if err := fail("203.0.113.1"); !errors.As(err, &b) {
		t.Fatalf("blocked IP was evicted during table churn: %v", err)
	}

	// 3. Sixth IP fails MaxFails times -> must get blocked (not dropped fail-open).
	for i := 0; i < g.MaxFails; i++ {
		now = now.Add(time.Second)
		if err := fail("192.0.2.77"); err != nil {
			t.Fatalf("sixth IP attempt %d: %v", i+1, err)
		}
	}
	if err := fail("192.0.2.77"); !errors.As(err, &b) {
		t.Fatalf("sixth IP was not blocked when table was full: %v", err)
	}

	// 4. Fill the third and final slot with an active block: unknown IPs fail closed (429).
	for i := 0; i < g.MaxFails; i++ {
		now = now.Add(time.Second)
		if err := fail("192.0.2.88"); err != nil {
			t.Fatalf("third blocked IP attempt %d: %v", i+1, err)
		}
	}
	if _, err := g.begin("192.0.2.99"); !errors.Is(err, errLoginBusy) {
		t.Fatalf("expected fail-closed errLoginBusy when all maxIPs slots hold active bans, got %v", err)
	}
}
