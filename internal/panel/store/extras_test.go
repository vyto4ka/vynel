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
