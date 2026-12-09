package gateway

import (
	"net"
	"testing"
	"time"
)

func TestLimitListenerCapsConcurrentConnections(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	lis := newLimitListener(raw, 2)
	defer lis.Close()

	accepted := make(chan net.Conn, 4)
	go func() {
		for {
			c, err := lis.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()

	d1, err := net.Dial("tcp", lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer d1.Close()
	s1 := <-accepted

	d2, err := net.Dial("tcp", lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	s2 := <-accepted

	// Third connection must stay queued until one of the first two closes.
	d3, err := net.Dial("tcp", lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer d3.Close()

	select {
	case c := <-accepted:
		c.Close()
		t.Fatal("limitListener accepted 3rd connection while 2 were still open")
	case <-time.After(100 * time.Millisecond):
	}

	s1.Close()
	// Double close must not release the semaphore twice.
	s1.Close()

	select {
	case s3 := <-accepted:
		s3.Close()
	case <-time.After(2 * time.Second):
		t.Fatal("limitListener did not unblock 3rd connection after closing 1st")
	}
	s2.Close()
}

func TestJoinGuardWindowAndExpiry(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	jg := newJoinGuard()
	jg.now = func() time.Time { return now }

	for i := 0; i < joinFailLimit-1; i++ {
		jg.fail("198.51.100.5")
		if jg.blocked("198.51.100.5") {
			t.Fatalf("blocked too early at attempt %d", i+1)
		}
	}
	jg.fail("198.51.100.5")
	if !jg.blocked("198.51.100.5") {
		t.Fatal("expected IP to be blocked at joinFailLimit")
	}
	now = now.Add(joinBlockFor + time.Second)
	if jg.blocked("198.51.100.5") {
		t.Fatal("expected block to expire after joinBlockFor")
	}
	jg.fail("198.51.100.5")
	jg.ok("198.51.100.5")
	if len(jg.m) != 0 {
		t.Fatalf("ok() did not clear failure entry: %v", jg.m)
	}
}
