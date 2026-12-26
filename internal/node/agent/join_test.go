package agent

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/vyto4ka/vynel/internal/node/inventory"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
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

func TestCommandSetPanel(t *testing.T) {
	dir := t.TempDir()
	orig := panelInfo{Addr: "31.76.8.53:9443", SNI: "gw-dffae9.internal", NodeID: 5, NodeCode: "DE2"}
	raw, _ := json.Marshal(orig)
	if err := os.WriteFile(filepath.Join(dir, filePanel), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	restarted := false
	a := &Agent{
		cfg: Config{
			DataDir: dir,
			Restart: func() { restarted = true },
		},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	payload, _ := json.Marshal(map[string]string{"addr": "203.0.113.99:9443"})
	res, after := a.command(context.Background(), &nodev1.Command{
		Id:      "c1",
		Action:  nodev1.Command_ACTION_SET_PANEL,
		Payload: payload,
	})
	if res.Error != "" {
		t.Fatalf("unexpected error: %s", res.Error)
	}
	if after == nil {
		t.Fatal("expected restart callback after ACTION_SET_PANEL")
	}
	after()
	if !restarted {
		t.Fatal("restart callback did not execute")
	}
	got, err := loadPanelInfo(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Addr != "203.0.113.99:9443" || got.SNI != orig.SNI || got.NodeID != orig.NodeID || got.NodeCode != orig.NodeCode {
		t.Fatalf("unexpected updated panel.json: %+v", got)
	}

	// Invalid address must fail without scheduling a restart.
	badPayload, _ := json.Marshal(map[string]string{"addr": "not-a-host-port"})
	res, after = a.command(context.Background(), &nodev1.Command{
		Id:      "c2",
		Action:  nodev1.Command_ACTION_SET_PANEL,
		Payload: badPayload,
	})
	if res.Error == "" || after != nil {
		t.Fatalf("expected invalid addr rejection without restart, got res=%+v after=%v", res, after != nil)
	}

	// Local in-process node without panel.json must reject cleanly.
	localAgent := &Agent{
		cfg: Config{DataDir: t.TempDir(), Restart: func() {}},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	res, after = localAgent.command(context.Background(), &nodev1.Command{
		Id:      "c3",
		Action:  nodev1.Command_ACTION_SET_PANEL,
		Payload: payload,
	})
	if res.Error == "" || after != nil {
		t.Fatalf("expected missing panel.json rejection, got res=%+v after=%v", res, after != nil)
	}
}

type lostPanelSwitchAck struct {
	ctx     context.Context
	command *nodev1.Command
}

func (c *lostPanelSwitchAck) Send(m *nodev1.NodeMessage) error {
	if result := m.GetResult(); result != nil {
		return io.ErrClosedPipe
	}
	return nil
}

func (c *lostPanelSwitchAck) Recv() (*nodev1.PanelMessage, error) {
	if c.command != nil {
		m := &nodev1.PanelMessage{Msg: &nodev1.PanelMessage_Command{Command: c.command}}
		c.command = nil
		return m, nil
	}
	<-c.ctx.Done()
	return nil, c.ctx.Err()
}

func TestPanelSwitchRestartsAfterLostAck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, filePanel)
	if err := writeAtomic(path, []byte(`{"addr":"127.0.0.1:2000","sni":"panel.example.test","node_id":5}`)); err != nil {
		t.Fatal(err)
	}
	// A temporary file left by process termination before rename cannot obscure panel.json.
	if err := os.WriteFile(filepath.Join(dir, ".panel.json-interrupted"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := loadPanelInfo(dir)
	if err != nil || before.Addr != "127.0.0.1:2000" {
		t.Fatalf("previous panel: %+v, %v", before, err)
	}
	restarts := 0
	a, err := New(Config{
		DataDir: dir, Manual: true,
		Restart:    func() { restarts++ },
		CheckFacts: func() []string { return nil },
		Addresses:  func() []*nodev1.Address { return nil },
		Inventory:  func(context.Context) inventory.Snapshot { return inventory.Snapshot{} },
		Dial: func(ctx context.Context) (Conn, error) {
			return &lostPanelSwitchAck{ctx: ctx, command: &nodev1.Command{
				Id: "switch", Action: nodev1.Command_ACTION_SET_PANEL, Payload: []byte(`{"addr":"127.0.0.1:2001"}`),
			}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.session(t.Context()); !errors.Is(err, io.ErrClosedPipe) || restarts != 1 {
		t.Fatalf("lost ack: err=%v, restarts=%d", err, restarts)
	}
	after, err := loadPanelInfo(dir)
	if err != nil || after.Addr != "127.0.0.1:2001" || after.SNI != before.SNI || after.NodeID != before.NodeID {
		t.Fatalf("panel config after restart: %+v, %v", after, err)
	}
}
