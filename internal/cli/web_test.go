package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestPrintWebUsesEffectiveListen(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := service.New(st)
	if err := s.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, st.DB, service.SettingWebPort, "2097"); err != nil {
		t.Fatal(err)
	}
	s.Invalidate()
	var out bytes.Buffer
	if err := printWeb(ctx, &out, s, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "http://127.0.0.1:12097/") ||
		!strings.Contains(out.String(), "ssh -L 2097:127.0.0.1:12097") {
		t.Fatalf("wrong effective listener in web status: %s", &out)
	}
}
