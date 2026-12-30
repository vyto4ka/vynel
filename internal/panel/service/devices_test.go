package service

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
)

func TestWithFirstConfigUsername(t *testing.T) {
	vmessJSON, _ := json.Marshal(map[string]any{"v": "2", "ps": "External VMess", "add": "1.2.3.4", "port": "443", "id": "uuid"})
	vmessRaw := "vmess://" + base64.StdEncoding.EncodeToString(vmessJSON)
	wgRaw := "[Interface]\nPrivateKey = abc\n[Peer]\nPublicKey = def\n"

	cases := []struct {
		name       string
		hosts      []Host
		username   string
		wantRemark string
		wantSecond string
		checkRaw   func(t *testing.T, raw string)
	}{
		{
			name:       "plain hosts only first updated",
			hosts:      []Host{{Remark: "🇩🇪 Германия"}, {Remark: "🇳🇱 Нидерланды"}},
			username:   "vasya",
			wantRemark: "🇩🇪 Германия · vasya",
			wantSecond: "🇳🇱 Нидерланды",
		},
		{
			name:       "fallback to tag when remark empty",
			hosts:      []Host{{Tag: "de-reality"}},
			username:   "vasya",
			wantRemark: "de-reality · vasya",
		},
		{
			name:       "fallback to username when remark tag address empty",
			hosts:      []Host{{}},
			username:   "vasya",
			wantRemark: "vasya",
		},
		{
			name:       "idempotent when suffix already present",
			hosts:      []Host{{Remark: "🇩🇪 Германия · vasya"}},
			username:   "vasya",
			wantRemark: "🇩🇪 Германия · vasya",
		},
		{
			name:       "raw trojan URI rewrites fragment",
			hosts:      []Host{{Remark: "Ext Trojan", Raw: "trojan://secret@example.com:443?sni=example.com#Ext%20Trojan"}},
			username:   "vasya",
			wantRemark: "Ext Trojan · vasya",
			checkRaw: func(t *testing.T, raw string) {
				t.Helper()
				if !strings.HasSuffix(raw, "#Ext%20Trojan%20%C2%B7%20vasya") {
					t.Fatalf("unexpected raw URI: %s", raw)
				}
			},
		},
		{
			name:       "raw vmess updates ps inside base64 JSON",
			hosts:      []Host{{Remark: vmessRaw, Raw: vmessRaw}},
			username:   "vasya",
			wantRemark: "External VMess · vasya",
			checkRaw: func(t *testing.T, raw string) {
				t.Helper()
				b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(raw, "vmess://"))
				if err != nil {
					t.Fatalf("decode vmess: %v", err)
				}
				var doc map[string]any
				if err := json.Unmarshal(b, &doc); err != nil {
					t.Fatalf("unmarshal vmess: %v", err)
				}
				if doc["ps"] != "External VMess · vasya" {
					t.Fatalf("vmess ps = %v, want %q", doc["ps"], "External VMess · vasya")
				}
			},
		},
		{
			name:       "raw wireguard INI left untouched",
			hosts:      []Host{{Remark: "WG", Raw: wgRaw}},
			username:   "vasya",
			wantRemark: "WG · vasya",
			checkRaw: func(t *testing.T, raw string) {
				t.Helper()
				if raw != wgRaw {
					t.Fatalf("wireguard INI modified: %q", raw)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			origFirst := tc.hosts[0]
			got := WithFirstConfigUsername(tc.hosts, tc.username)
			if tc.hosts[0].Remark != origFirst.Remark {
				t.Fatal("input slice was mutated")
			}
			if got[0].Remark != tc.wantRemark {
				t.Fatalf("got[0].Remark = %q, want %q", got[0].Remark, tc.wantRemark)
			}
			if tc.wantSecond != "" && got[1].Remark != tc.wantSecond {
				t.Fatalf("got[1].Remark = %q, want %q", got[1].Remark, tc.wantSecond)
			}
			if tc.checkRaw != nil {
				tc.checkRaw(t, got[0].Raw)
			}
		})
	}

	if got := WithFirstConfigUsername(nil, "vasya"); len(got) != 0 {
		t.Fatalf("nil hosts: %v", got)
	}
	hs := []Host{{Remark: "NL"}}
	if got := WithFirstConfigUsername(hs, "  "); got[0].Remark != "NL" {
		t.Fatalf("blank username modified remark: %q", got[0].Remark)
	}
}

func TestSubBasicsFirstConfigUsernameSetting(t *testing.T) {
	f := newFixture(t)
	if !f.s.SubFirstUsernameEnabled(f.ctx) {
		t.Fatal("SubFirstUsernameEnabled must be true by default")
	}
	if b := f.s.SubBasicsGet(f.ctx); b.FirstConfigUsername == nil || !*b.FirstConfigUsername {
		t.Fatalf("SubBasicsGet default FirstConfigUsername = %v, want true", b.FirstConfigUsername)
	}

	off := false
	must0(t, f.s.SetSubBasics(f.ctx, ActorCLI, SubBasics{Title: "VPN", UpdateHours: 12, FirstConfigUsername: &off}))
	if f.s.SubFirstUsernameEnabled(f.ctx) {
		t.Fatal("expected SubFirstUsernameEnabled = false after toggle off")
	}

	// Saving SubBasics with nil FirstConfigUsername preserves the stored toggle.
	must0(t, f.s.SetSubBasics(f.ctx, ActorCLI, SubBasics{Title: "Custom", UpdateHours: 6}))
	if f.s.SubFirstUsernameEnabled(f.ctx) {
		t.Fatal("expected nil FirstConfigUsername to preserve false")
	}

	on := true
	must0(t, f.s.SetSubBasics(f.ctx, ActorCLI, SubBasics{Title: "Custom", UpdateHours: 6, FirstConfigUsername: &on}))
	if !f.s.SubFirstUsernameEnabled(f.ctx) {
		t.Fatal("expected SubFirstUsernameEnabled = true after toggle on")
	}
}

func TestInactiveDeviceAutoRelease(t *testing.T) {
	f := newFixture(t)
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingHWIDLimit, "1"))
	nl, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl"}))

	t.Run("silent_3_days_freed_by_maintenance_without_reconcile", func(t *testing.T) {
		u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "silent_u"}))
		v, err := f.s.CheckDevice(f.ctx, u, DeviceInfo{HWID: "dev-1", Model: "Phone", IP: "198.51.100.1"})
		if err != nil || !v.OK {
			t.Fatalf("register dev-1: v=%+v err=%v", v, err)
		}
		lastEvBefore, err := store.LastEventID(f.ctx, f.s.st.DB)
		must0(t, err)

		// 2 days 23 hours: still within 3-day window.
		f.now = f.now.Add(71 * time.Hour)
		n, err := f.s.PruneInactiveDevices(f.ctx)
		if err != nil || n != 0 {
			t.Fatalf("at 71h pruned=%d err=%v, want 0", n, err)
		}

		// 3 days + 1 second: freed by Maintenance.
		f.now = f.now.Add(time.Hour + time.Second)
		must0(t, f.s.Maintenance(f.ctx, false))

		devs := must(f.s.Devices(f.ctx, u.ID))
		if len(devs) != 0 {
			t.Fatalf("expected dev-1 to be released after 3d silence, still have %d", len(devs))
		}
		var audits int
		must0(t, f.s.st.DB.QueryRowContext(f.ctx, `SELECT count(*) FROM audit_log WHERE entity_id=? AND action='device.auto_delete'`, u.ID).Scan(&audits))
		if audits != 1 {
			t.Fatalf("expected 1 device.auto_delete audit row, got %d", audits)
		}
		lastEvAfter, err := store.LastEventID(f.ctx, f.s.st.DB)
		must0(t, err)
		if lastEvAfter != lastEvBefore {
			t.Fatalf("device.expired moved reconciler LastEventID: %d -> %d", lastEvBefore, lastEvAfter)
		}
	})

	t.Run("single_device_kept_when_user_has_traffic_on_different_ip", func(t *testing.T) {
		u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "single_active"}))
		v, err := f.s.CheckDevice(f.ctx, u, DeviceInfo{HWID: "dev-solo", IP: "198.51.100.10"})
		if err != nil || !v.OK {
			t.Fatalf("register dev-solo: v=%+v err=%v", v, err)
		}
		// Advance 2 days and record traffic (without refreshing subscription and without matching IP).
		f.now = f.now.Add(48 * time.Hour)
		must0(t, f.s.IngestStats(f.ctx, nl.ID, &nodev1.StatsBatch{
			Epoch: "e1", Seq: 1, Ts: f.now.Unix(),
			Users: []*nodev1.UserTraffic{{Email: UserEmail(u.ID), Up: 100, Down: 200}},
		}))
		// Advance another 2 days (4 days since sub fetch, 2 days since traffic): must stay.
		f.now = f.now.Add(48 * time.Hour)
		n, err := f.s.PruneInactiveDevices(f.ctx)
		if err != nil || n != 0 {
			t.Fatalf("active single device was pruned: n=%d err=%v", n, err)
		}
		// Advance another 2 days (4 days since traffic too): now freed.
		f.now = f.now.Add(48 * time.Hour)
		n, err = f.s.PruneInactiveDevices(f.ctx)
		if err != nil || n != 1 {
			t.Fatalf("expected silent single device to be pruned: n=%d err=%v", n, err)
		}
	})

	t.Run("multi_device_frees_only_silent_device_even_when_other_eats_traffic", func(t *testing.T) {
		lim := int64(2)
		u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "multi_u", HWIDLimit: &lim}))
		v1, err := f.s.CheckDevice(f.ctx, u, DeviceInfo{HWID: "phone", IP: "198.51.100.21"})
		if err != nil || !v1.OK {
			t.Fatalf("register phone: %+v %v", v1, err)
		}
		v2, err := f.s.CheckDevice(f.ctx, u, DeviceInfo{HWID: "laptop", IP: "198.51.100.22"})
		if err != nil || !v2.OK {
			t.Fatalf("register laptop: %+v %v", v2, err)
		}
		v3, err := f.s.CheckDevice(f.ctx, u, DeviceInfo{HWID: "tablet", IP: "198.51.100.23"})
		if err != nil || !v3.Full {
			t.Fatalf("expected 3rd device rejected at 2/2: %+v %v", v3, err)
		}

		// Advance 2 days: phone is active via IP traffic (no sub refresh needed) and user is online;
		// laptop is silent; tablet is silent.
		f.now = f.now.Add(48 * time.Hour)
		must0(t, f.s.RecordIPs(f.ctx, nl.ID, map[string][]string{UserEmail(u.ID): {"198.51.100.21"}}))
		must0(t, f.s.IngestStats(f.ctx, nl.ID, &nodev1.StatsBatch{
			Epoch: "e2", Seq: 1, Ts: f.now.Unix(),
			Users:  []*nodev1.UserTraffic{{Email: UserEmail(u.ID), Down: 500}},
			Online: []*nodev1.OnlineUser{{Email: UserEmail(u.ID), Ips: 1}},
		}))

		// Advance another 2 days (4 days since both devices' sub fetch, 2 days since phone's IP traffic).
		f.now = f.now.Add(48 * time.Hour)
		// PreviewDevice should show 1/2 (phone kept, laptop stale) and allow tablet.
		pv, err := f.s.PreviewDevice(f.ctx, u, DeviceInfo{HWID: "tablet", IP: "198.51.100.23"})
		if err != nil || !pv.OK || pv.Count != 1 {
			t.Fatalf("PreviewDevice should see freed slot: pv=%+v err=%v", pv, err)
		}
		// CheckDevice frees stale laptop on-demand and admits tablet!
		cv, err := f.s.CheckDevice(f.ctx, u, DeviceInfo{HWID: "tablet", IP: "198.51.100.23"})
		if err != nil || !cv.OK || cv.Count != 2 {
			t.Fatalf("CheckDevice should prune stale laptop and admit tablet: cv=%+v err=%v", cv, err)
		}
		devs := must(f.s.Devices(f.ctx, u.ID))
		hwids := map[string]bool{}
		for _, d := range devs {
			hwids[d.HWID] = true
		}
		if len(hwids) != 2 || !hwids["phone"] || !hwids["tablet"] || hwids["laptop"] {
			t.Fatalf("expected phone+tablet kept and laptop pruned, got %+v", hwids)
		}
	})

	t.Run("setting_zero_disables_auto_release_and_custom_days_work", func(t *testing.T) {
		u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "custom_ttl"}))
		v, err := f.s.CheckDevice(f.ctx, u, DeviceInfo{HWID: "dev-keep", IP: "198.51.100.30"})
		if err != nil || !v.OK {
			t.Fatalf("register dev-keep: %+v %v", v, err)
		}
		must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingHWIDInactiveDays, "0"))
		f.now = f.now.Add(10 * 24 * time.Hour)
		if n, err := f.s.PruneInactiveDevices(f.ctx); err != nil || n != 0 {
			t.Fatalf("disabled auto-release still pruned: n=%d err=%v", n, err)
		}
		v2, err := f.s.CheckDevice(f.ctx, u, DeviceInfo{HWID: "dev-other", IP: "198.51.100.31"})
		if err != nil || !v2.Full {
			t.Fatalf("expected limit enforced when inactive_days=0: %+v %v", v2, err)
		}

		// Custom 7 days: device is 10d old -> freed.
		must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingHWIDInactiveDays, "7"))
		v3, err := f.s.CheckDevice(f.ctx, u, DeviceInfo{HWID: "dev-other", IP: "198.51.100.31"})
		if err != nil || !v3.OK || v3.Count != 1 {
			t.Fatalf("expected 10d-old device pruned under 7d TTL: %+v %v", v3, err)
		}
	})
}
