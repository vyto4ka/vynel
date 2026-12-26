package store

import "testing"

func TestExternalFetchRejectsSupersededSource(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sub := &ExternalSub{Name: "source", URL: "https://a.example.test/sub", Enabled: true}
	check(CreateExternalSub(ctx, st.DB, sub))
	load := func() *ExternalSub {
		t.Helper()
		e, err := GetExternalSub(ctx, st.DB, sub.ID)
		check(err)
		return e
	}
	publish := func(e *ExternalSub, links, msg string, accepted bool) {
		t.Helper()
		ok, err := SetExternalFetch(ctx, st.DB, e, links, msg)
		check(err)
		if ok != accepted {
			t.Fatalf("fetch accepted = %v, want %v", ok, accepted)
		}
	}
	a := load()
	publish(a, "old copy", "", true)
	sub.URL = "https://b.example.test/sub"
	check(UpdateExternalSub(ctx, st.DB, sub))
	b := load()
	if b.Links != "" || b.FetchedAt != nil || b.Error != "" {
		t.Fatal("a different source retained an old copy")
	}
	publish(b, "new copy", "", true)
	publish(a, "late copy", "", false)
	publish(a, "", "late error", false)
	if got := load(); got.Links != "new copy" || got.Error != "" {
		t.Fatal("late fetch modified the new copy")
	}
	sub.Name = "renamed"
	check(UpdateExternalSub(ctx, st.DB, sub))
	publish(b, "newer copy", "", true)
	sub.DeviceModel = "new identity"
	check(UpdateExternalSub(ctx, st.DB, sub))
	publish(b, "", "old identity", false)
	sub.URL, sub.DeviceModel = a.URL, a.DeviceModel
	check(UpdateExternalSub(ctx, st.DB, sub))
	publish(a, "very late copy", "", false)
}

func TestUpdateExternalSubKeepsStateWhenSourceUnchanged(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	sub := &ExternalSub{
		Name:    "source",
		URL:     "https://a.example.test/sub",
		Enabled: true,
		FetchIdentity: FetchIdentity{
			UserAgent:   "ua-1",
			HWID:        "hwid-1",
			DeviceOS:    "linux",
			OSVersion:   "1.0",
			DeviceModel: "model-1",
		},
	}
	check(CreateExternalSub(ctx, st.DB, sub))

	seedFetchState := func() *ExternalSub {
		t.Helper()
		attempt, err := BeginExternalFetch(ctx, st.DB, sub.ID)
		check(err)
		ok, err := SetExternalFetch(ctx, st.DB, attempt, "vless://example", "")
		check(err)
		if !ok {
			t.Fatal("expected links fetch to apply")
		}
		ok, err = SetExternalFetch(ctx, st.DB, attempt, "", "temporary failure")
		check(err)
		if !ok {
			t.Fatal("expected error fetch to apply")
		}
		got, err := GetExternalSub(ctx, st.DB, sub.ID)
		check(err)
		if got.Links != "vless://example" || got.FetchedAt == nil || got.AttemptedAt == nil || got.Error != "temporary failure" {
			t.Fatalf("unexpected seeded state: %+v", got)
		}
		return got
	}

	before := seedFetchState()
	sub.Name = "renamed"
	sub.Enabled = false
	check(UpdateExternalSub(ctx, st.DB, sub))
	after := func() *ExternalSub {
		t.Helper()
		got, err := GetExternalSub(ctx, st.DB, sub.ID)
		check(err)
		return got
	}()
	if after.Name != "renamed" || after.Enabled {
		t.Fatalf("metadata not updated: %+v", after)
	}
	if after.Links != before.Links || after.Error != before.Error ||
		after.FetchedAt == nil || *after.FetchedAt != *before.FetchedAt ||
		after.AttemptedAt == nil || *after.AttemptedAt != *before.AttemptedAt ||
		after.SourceVersion != before.SourceVersion {
		t.Fatalf("unchanged source reset fetch state: before=%+v after=%+v", before, after)
	}

	mutations := []struct {
		name  string
		apply func(*ExternalSub)
	}{
		{"url", func(e *ExternalSub) { e.URL = "https://b.example.test/sub" }},
		{"user_agent", func(e *ExternalSub) { e.UserAgent = "ua-2" }},
		{"hwid", func(e *ExternalSub) { e.HWID = "hwid-2" }},
		{"device_os", func(e *ExternalSub) { e.DeviceOS = "ios" }},
		{"os_version", func(e *ExternalSub) { e.OSVersion = "2.0" }},
		{"device_model", func(e *ExternalSub) { e.DeviceModel = "model-2" }},
	}
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			prev := seedFetchState()
			tc.apply(sub)
			check(UpdateExternalSub(ctx, st.DB, sub))
			got, err := GetExternalSub(ctx, st.DB, sub.ID)
			check(err)
			if got.Links != "" || got.FetchedAt != nil || got.AttemptedAt != nil || got.Error != "" {
				t.Fatalf("%s change retained old fetch state: %+v", tc.name, got)
			}
			if got.SourceVersion != prev.SourceVersion+1 {
				t.Fatalf("%s change source_version = %d, want %d", tc.name, got.SourceVersion, prev.SourceVersion+1)
			}
		})
	}
}
