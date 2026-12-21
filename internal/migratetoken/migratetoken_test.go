package migratetoken

import (
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	in := Token{
		URL:        "https://panel.example.com:8443/k9Qm2xT7aB3c/",
		IP:         "198.51.100.20",
		CertSHA256: strings.Repeat("ab", 32),
		Secret:     "0123456789abcdef0123456789abcdef",
	}
	out, err := Parse(in.Encode())
	if err != nil {
		t.Fatal(err)
	}
	if out != in {
		t.Fatalf("got %+v, want %+v", out, in)
	}
}

func TestRejects(t *testing.T) {
	bad := []string{
		"",
		"garbage",
		"vyn1.abc",
		"vynm1.!!!",
		Token{URL: "ftp://panel.example.com/x/", Secret: "0123456789abcdef"}.Encode(),
		Token{URL: "https://user:pass@panel.example.com/x/", Secret: "0123456789abcdef"}.Encode(),
		Token{URL: "https://panel.example.com/x/", IP: "not-an-ip", Secret: "0123456789abcdef"}.Encode(),
		Token{URL: "https://panel.example.com/x/", CertSHA256: "short", Secret: "0123456789abcdef"}.Encode(),
		Token{URL: "https://panel.example.com/x/", CertSHA256: strings.Repeat("z", 64), Secret: "0123456789abcdef"}.Encode(),
		Token{URL: "https://panel.example.com/x/", Secret: "short"}.Encode(),
	}
	for _, s := range bad {
		if _, err := Parse(s); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
}
