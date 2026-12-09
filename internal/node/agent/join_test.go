package agent

import (
	"context"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestFormatJoinError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "x509 certificate not yet valid",
			err:  status.Error(codes.Unavailable, `connection error: desc = "transport: authentication handshake failed: x509: certificate has expired or is not yet valid: current time 2026-11-22T10:40:22Z is before 2026-11-24T03:00:29Z"`),
			want: "системные часы",
		},
		{
			name: "typed x509 expired error",
			err:  x509.CertificateInvalidError{Reason: x509.Expired},
			want: "timedatectl",
		},
		{
			name: "token rejected",
			err:  status.Error(codes.PermissionDenied, "token expired"),
			want: "панель отклонила токен",
		},
		{
			name: "wrong CA",
			err:  errors.New("panel certificate is not signed by the pinned CA"),
			want: "отвечает другой сервер или панель",
		},
		{
			name: "connection refused",
			err:  status.Error(codes.Unavailable, "dial tcp 203.0.113.10:9443: connect: connection refused"),
			want: "не удалось подключиться к панели",
		},
		{
			name: "deadline exceeded",
			err:  context.DeadlineExceeded,
			want: "не удалось подключиться к панели",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatJoinError("203.0.113.10:9443", tt.err)
			if !strings.Contains(got.Error(), tt.want) {
				t.Fatalf("got %q, want substring %q", got.Error(), tt.want)
			}
			if !errors.Is(got, tt.err) {
				t.Fatalf("wrapped error lost original error: %v", got)
			}
		})
	}
}

func TestPanelIP(t *testing.T) {
	if got := panelIP(""); got != "" {
		t.Fatalf("empty dir = %q", got)
	}
	cases := []struct {
		addr string
		want string
	}{
		{"203.0.113.10:9443", "203.0.113.10"},
		{"[2001:db8::1]:9443", "2001:db8::1"},
		{"127.0.0.1:9443", ""},
		{"[::1]:9443", ""},
		{"panel.example.com:9443", ""},
		{"bad-addr", ""},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, filePanel), []byte(`{"addr":"`+tc.addr+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := panelIP(dir); got != tc.want {
			t.Errorf("panelIP(%q) = %q, want %q", tc.addr, got, tc.want)
		}
	}
}
