package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFindUserIncludesSubscription(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/users" || r.URL.Query().Get("username") != "alice" || r.URL.Query().Get("include") != "subscription" {
			t.Errorf("unexpected request %s", r.URL)
		}
		fmt.Fprint(w, `{"items":[{"id":7,"username":"alice","subscription_url":"https://example.test/sub"}],"total":1}`)
	}))
	defer srv.Close()
	c := Client{Base: srv.URL + "/api/v1/", HTTP: srv.Client()}
	u, err := c.FindUser("alice")
	if err != nil || u == nil || u.SubscriptionURL == nil {
		t.Fatalf("user = %+v, error = %v", u, err)
	}
}

func TestDoRetriesInterruptedBodyWithSameKey(t *testing.T) {
	var calls int
	var firstKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		key := r.Header.Get("Idempotency-Key")
		if calls == 1 {
			firstKey = key
			w.Header().Set("Content-Length", "20")
			fmt.Fprint(w, "{")
			return
		}
		if key == "" || key != firstKey {
			t.Errorf("retry changed the idempotency key")
		}
		fmt.Fprint(w, `{"id":7}`)
	}))
	defer srv.Close()
	c := Client{Base: srv.URL, HTTP: srv.Client(), Retries: 1}
	u, err := c.Extend(7, 1, "")
	if err != nil || u.ID != 7 || calls != 2 {
		t.Fatalf("extend = %+v, error = %v, calls = %d", u, err, calls)
	}
}
