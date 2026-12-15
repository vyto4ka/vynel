package cli

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func TestNodeNetworkFlagsFollowManualMode(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want bool
	}{
		{name: "managed default", want: true},
		{name: "manual default", args: []string{"--manual"}},
		{name: "manual explicit", args: []string{"--manual", "--tune-sysctl", "--firewall"}, want: true},
		{name: "managed explicit off", args: []string{"--tune-sysctl=false", "--firewall=false"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd, _, err := nodeCmd().Find([]string{"run"})
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.ParseFlags(tt.args); err != nil {
				t.Fatal(err)
			}
			manual, _ := cmd.Flags().GetBool("manual")
			for _, name := range []string{"tune-sysctl", "firewall"} {
				value, err := cmd.Flags().GetBool(name)
				if got := nodeNetworkEnabled(cmd, name, value, manual); err != nil || got != tt.want {
					t.Errorf("%s enabled = %v, want %v (%v)", name, got, tt.want, err)
				}
			}
		})
	}
}

func TestIPsUnitRetriesEnableWhenContentsMatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vynel-ips.service")
	var calls []string
	enableErr := errors.New("enable failed")
	systemctl := func(args ...string) ([]byte, error) {
		calls = append(calls, args[0])
		if len(calls) == 2 {
			return nil, enableErr
		}
		return nil, nil
	}
	if err := ensureIPsUnit(path, systemctl); !errors.Is(err, enableErr) {
		t.Fatalf("first enable: %v", err)
	}
	if err := ensureIPsUnit(path, systemctl); err != nil {
		t.Fatalf("retry enable: %v", err)
	}
	want := []string{"daemon-reload", "enable", "daemon-reload", "enable"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("systemctl calls = %v, want %v", calls, want)
	}
}
