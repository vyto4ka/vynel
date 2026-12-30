package usertransfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

func testStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func i64(v int64) *int64 { return &v }

// An export reads back the same users: names, tokens, limits, traffic, groups by name.
func TestUpsertClearsExplicitEmptyGroups(t *testing.T) {
	src, dst := seedPanel(t, testStore(t)), seedPanel(t, testStore(t))
	ctx := t.Context()
	if err := store.SetUserGroups(ctx, src.DB, mustUser(t, src, "alice").ID, nil); err != nil {
		t.Fatal(err)
	}
	f, err := Export(ctx, src, ExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	f, err = Unmarshal(data)
	if err != nil {
		t.Fatal(err)
	}
	rep := importTo(t, dst, f, ImportOptions{Mode: ModeUpsert})
	if rep.Updated != 2 {
		t.Fatalf("updated %d", rep.Updated)
	}
	groups, err := store.UserGroupIDs(ctx, dst.DB, mustUser(t, dst, "alice").ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) > 0 {
		t.Errorf("source empty, destination groups %v", groups)
	}
}

func TestExportImportRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	src, dst := seedPanel(t, st), testStore(t)

	f, err := Export(ctx, src, ExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Meta.Source != SourceVynel || f.Meta.Format != Format || f.Meta.Users != 2 {
		t.Fatalf("meta: %+v", f.Meta)
	}
	rep := importTo(t, dst, f, ImportOptions{})
	if rep.Created != 2 || rep.Failed != 0 || rep.Skipped != 0 {
		t.Fatalf("report: %+v", rep)
	}
	for _, name := range []string{"alice", "bob"} {
		u, err := store.GetUserByUsername(ctx, dst.DB, name)
		if err != nil {
			t.Fatalf("user %s: %v", name, err)
		}
		orig, _ := store.GetUserByUsername(ctx, src.DB, name)
		if u.UUID != orig.UUID || u.SubToken != orig.SubToken {
			t.Errorf("%s: uuid/subToken not preserved: %q/%q", name, u.UUID, u.SubToken)
		}
		if u.Status != orig.Status || deref(u.ExpireAt) != deref(orig.ExpireAt) || deref(u.TrafficLimitBytes) != deref(orig.TrafficLimitBytes) {
			t.Errorf("%s: fields not copied: %+v vs %+v", name, u, orig)
		}
	}
	// Groups by name: dst has a group with the same name.
	if err := store.CreateGroup(ctx, dst.DB, &store.Group{Name: "friends"}); err != nil {
		t.Fatal(err)
	}
	rep = importTo(t, dst, f, ImportOptions{Mode: ModeUpsert})
	if rep.Updated != 2 {
		t.Fatalf("upsert report: %+v", rep)
	}
	ids, err := store.UserGroupIDs(ctx, dst.DB, mustUser(t, dst, "alice").ID)
	if err != nil || len(ids) != 1 {
		t.Errorf("alice groups after import: %v (%v)", ids, err)
	}
}

func seedPanel(t *testing.T, st *store.Store) *store.Store {
	t.Helper()
	ctx := context.Background()
	if err := store.CreateGroup(ctx, st.DB, &store.Group{Name: "friends"}); err != nil {
		t.Fatal(err)
	}
	g, _ := store.GetGroupByName(ctx, st.DB, "friends")
	for _, u := range []*store.User{
		{Username: "alice", UUID: "uuid-alice", SubToken: "token-alice", Status: store.StatusActive, ExpireAt: i64(2e9), TrafficLimitBytes: i64(1 << 30), TrafficUsedBytes: 777, ResetStrategy: "no", ClientType: "auto"},
		{Username: "bob", UUID: "uuid-bob", SubToken: "token-bob", Status: store.StatusDisabled, ResetStrategy: "month", Note: "from bob's server"},
	} {
		if err := store.CreateUser(ctx, st.DB, u); err != nil {
			t.Fatal(err)
		}
		if err := store.SetUserGroups(ctx, st.DB, u.ID, []int64{g.ID}); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func mustUser(t *testing.T, st *store.Store, name string) *store.User {
	t.Helper()
	u, err := store.GetUserByUsername(context.Background(), st.DB, name)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func importTo(t *testing.T, st *store.Store, f *ExportFile, opt ImportOptions) *Report {
	t.Helper()
	im := NewImporter(st, opt)
	im.NewTokenFn = func() (string, error) { return "minted-" + f.Meta.Source, nil }
	im.OnUnknownGroup = func(string) {}
	rep, err := im.Import(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// Import modes: skip leaves the local user, upsert rewrites him, rename lands both.
func TestImportModes(t *testing.T) {
	ctx := context.Background()
	f := &ExportFile{Meta: ExportMeta{Format: Format, Source: SourceVynel, Users: 1},
		Users: []TransferUser{{Username: "carl", UUID: "uuid-carl", SubToken: "token-carl", Status: store.StatusActive}}}

	local := func(t *testing.T) (*store.Store, *store.User) {
		st := testStore(t)
		u := &store.User{Username: "carl", UUID: "local-uuid", SubToken: "local-token", Status: store.StatusActive, ResetStrategy: "no"}
		if err := store.CreateUser(ctx, st.DB, u); err != nil {
			t.Fatal(err)
		}
		return st, u
	}

	t.Run("skip", func(t *testing.T) {
		st, before := local(t)
		rep := importTo(t, st, f, ImportOptions{})
		if rep.Skipped != 1 || rep.Created != 0 {
			t.Fatalf("%+v", rep)
		}
		if got := mustUser(t, st, "carl"); got.UUID != before.UUID {
			t.Errorf("local user rewritten on skip")
		}
	})
	t.Run("upsert", func(t *testing.T) {
		st, u := local(t)
		u.LastResetAt = i64(123456)
		u.TrafficUsedBytes = 777
		if err := store.UpdateUser(ctx, st.DB, u); err != nil {
			t.Fatal(err)
		}
		rep := importTo(t, st, f, ImportOptions{Mode: ModeUpsert})
		if rep.Updated != 1 || rep.Created != 0 {
			t.Fatalf("%+v", rep)
		}
		got := mustUser(t, st, "carl")
		if got.UUID != "uuid-carl" || got.SubToken != "token-carl" {
			t.Errorf("upsert did not take the export: %+v", got)
		}
		if got.TrafficUsedBytes != 777 || deref(got.LastResetAt) != deref(u.LastResetAt) {
			t.Error("upsert lost the local traffic counter or reset date")
		}
	})
	t.Run("rename", func(t *testing.T) {
		st, _ := local(t)
		rep := importTo(t, st, f, ImportOptions{Mode: ModeRename})
		if rep.Created != 1 || rep.Renamed != 1 {
			t.Fatalf("%+v", rep)
		}
		if got := mustUser(t, st, "carl-2"); got.UUID != "uuid-carl" {
			t.Errorf("renamed user: %+v", got)
		}
		rep = importTo(t, st, f, ImportOptions{Mode: ModeRename})
		if rep.Skipped != 1 || rep.Failed != 0 || rep.Created != 0 {
			t.Fatalf("reimport of already renamed user: %+v", rep)
		}
	})
	t.Run("token reissue error", func(t *testing.T) {
		st, before := local(t)
		im := NewImporter(st, ImportOptions{Mode: ModeUpsert, ReissueTokens: true})
		im.NewTokenFn = func() (string, error) { return "", errors.New("generation failed") }
		rep, err := im.Import(ctx, f)
		if err != nil || rep.Failed != 1 || rep.Updated != 0 || len(rep.Links) != 0 {
			t.Fatalf("report after token generation failure: %+v, %v", rep, err)
		}
		if got := mustUser(t, st, "carl"); got.SubToken != before.SubToken {
			t.Error("failed token reissue changed the local subscription")
		}
	})
}

// DryRun touches nothing; reissue hands out new tokens and lists them.
func TestDryRunAndReissue(t *testing.T) {
	ctx := context.Background()
	f := &ExportFile{Meta: ExportMeta{Format: Format, Source: SourceVynel, Users: 1},
		Users: []TransferUser{{Username: "dana", UUID: "uuid-dana", SubToken: "token-dana", Status: store.StatusActive}}}

	st := testStore(t)
	rep := importTo(t, st, f, ImportOptions{DryRun: true})
	if rep.Created != 1 {
		t.Fatalf("dry-run report: %+v", rep)
	}
	if _, err := store.GetUserByUsername(ctx, st.DB, "dana"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("dry-run wrote a user: %v", err)
	}

	importTo(t, st, f, ImportOptions{ReissueTokens: true})
	d := mustUser(t, st, "dana")
	if d.SubToken == "token-dana" {
		t.Errorf("token not reissued: %q", d.SubToken)
	}
	if rep.Links != nil {
		t.Errorf("links without LinkFn: %v", rep.Links)
	}
}

func TestDryRunMatchesImportWithRepeatedAndRejectedRows(t *testing.T) {
	for _, mode := range []string{ModeSkip, ModeUpsert, ModeRename} {
		t.Run(mode, func(t *testing.T) {
			st := testStore(t)
			ctx := t.Context()
			_, err := st.DB.ExecContext(ctx, `
				CREATE TRIGGER reject_test_group BEFORE INSERT ON user_groups
				WHEN NEW.group_id IN (SELECT id FROM groups WHERE name = 'rejected')
				BEGIN SELECT RAISE(ABORT, 'rejected test group'); END;`)
			if err != nil {
				t.Fatal(err)
			}
			first := TransferUser{Username: "test-user", UUID: "uuid-first", SubToken: "token-first", Groups: []string{"accepted"}}
			rejected := first
			rejected.Groups = []string{"rejected"}
			rename := TransferUser{Username: first.Username, UUID: "uuid-second", SubToken: "token-second"}
			f := &ExportFile{Users: []TransferUser{rejected, first, first, rename}}
			preview := importTo(t, st, f, ImportOptions{Mode: mode, DryRun: true, CreateGroups: true})
			users, err := store.ListUsers(ctx, st.DB, store.UserFilter{})
			if err != nil || len(users) != 0 {
				t.Fatalf("preview persisted users: %d, %v", len(users), err)
			}
			groups, err := store.ListGroups(ctx, st.DB)
			if err != nil || len(groups) != 0 {
				t.Fatalf("preview persisted groups: %d, %v", len(groups), err)
			}
			actual := importTo(t, st, f, ImportOptions{Mode: mode, CreateGroups: true})
			if !reflect.DeepEqual(preview, actual) || actual.Failed != 1 || !reflect.DeepEqual(actual.CreatedGroups(), []string{"accepted"}) {
				t.Fatalf("preview = %+v, actual = %+v", preview, actual)
			}
			wantCreated, wantUpdated, wantSkipped, wantRenamed := 1, 0, 2, 0
			switch mode {
			case ModeUpsert:
				wantUpdated, wantSkipped = 2, 0
			case ModeRename:
				wantCreated, wantSkipped, wantRenamed = 2, 1, 1
			}
			if actual.Created != wantCreated || actual.Updated != wantUpdated || actual.Skipped != wantSkipped || actual.Renamed != wantRenamed {
				t.Fatalf("unexpected report: %+v", actual)
			}
		})
	}
}

func TestPreviewDoesNotHoldPanelWriter(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	seedPanel(t, st)
	tpl := &store.UserTemplate{Name: "default", ResetStrategy: "no", ClientType: "auto"}
	if err := store.CreateUserTemplate(ctx, st.DB, tpl); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateUser(ctx, st.DB, &store.User{
		Username: "templated", UUID: "uuid-templated", SubToken: "token-templated",
		Status: store.StatusActive, ResetStrategy: "no", TemplateID: &tpl.ID,
	}); err != nil {
		t.Fatal(err)
	}

	previewTmp := t.TempDir()
	t.Setenv("TMPDIR", previewTmp)

	f := &ExportFile{Users: []TransferUser{
		{Username: "preview", UUID: "uuid-preview", Groups: []string{"friends"}},
		{Username: "alice", UUID: "uuid-alice-other"},
		{Username: "bob", UUID: "uuid-bob"},
		{Username: "bad", UUID: ""},
	}}
	tokenSeq := 0
	im := NewImporter(st, ImportOptions{Mode: ModeRename, DryRun: true})
	im.NewTokenFn = func() (string, error) {
		if tokenSeq == 0 {
			if err := store.CreateUser(ctx, st.DB, &store.User{
				Username: "concurrent", UUID: "uuid-concurrent", SubToken: "token-concurrent", Status: store.StatusActive, ResetStrategy: "no",
			}); err != nil {
				return "", err
			}
		}
		tokenSeq++
		return fmt.Sprintf("token-preview-%d", tokenSeq), nil
	}
	rep, err := im.Import(ctx, f)
	if err != nil || rep.Created != 2 || rep.Renamed != 1 || rep.Skipped != 1 || rep.Failed != 1 {
		t.Fatalf("preview blocked writes or miscounted: %+v, %v", rep, err)
	}
	mustUser(t, st, "concurrent")
	for _, name := range []string{"preview", "alice-2"} {
		if _, err := store.GetUserByUsername(ctx, st.DB, name); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("preview reached the main database for %s: %v", name, err)
		}
	}
	if entries, err := os.ReadDir(previewTmp); err != nil || len(entries) != 0 {
		t.Fatalf("preview created temporary files in TMPDIR: %v, %v", entries, err)
	}

	upsertRep := importTo(t, st, &ExportFile{Users: []TransferUser{
		{Username: "templated", UUID: "uuid-templated", SubToken: "token-templated", Status: store.StatusActive, Note: "updated"},
	}}, ImportOptions{Mode: ModeUpsert, DryRun: true})
	if upsertRep.Updated != 1 || upsertRep.Failed != 0 {
		t.Fatalf("upsert preview report: %+v", upsertRep)
	}
	if got := mustUser(t, st, "templated"); got.Note != "" {
		t.Fatalf("upsert preview modified main database: %+v", got)
	}
}

func TestImportStopsOnCancellation(t *testing.T) {
	st := testStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	im := NewImporter(st, ImportOptions{})
	calls := 0
	im.NewTokenFn = func() (string, error) {
		calls++
		cancel()
		return "token-interrupted", nil
	}
	f := &ExportFile{Users: []TransferUser{
		{Username: "first", UUID: "uuid-first"},
		{Username: "second", UUID: "uuid-second"},
	}}
	if _, err := im.Import(ctx, f); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("canceled import returned %v after %d attempts", err, calls)
	}
}

func TestCanceledPreviewRowRollsBackItsSavepoint(t *testing.T) {
	st := testStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	im := NewImporter(st, ImportOptions{DryRun: true})
	if err := st.Tx(t.Context(), func(q store.DBTX) error {
		im.preview = q
		err := im.rowTx(ctx, func(q store.DBTX) error {
			if err := store.CreateUser(ctx, q, &store.User{
				Username: "preview", UUID: "uuid-preview", SubToken: "token-preview", Status: store.StatusActive, ResetStrategy: "no",
			}); err != nil {
				return err
			}
			cancel()
			return ctx.Err()
		})
		if !errors.Is(err, context.Canceled) {
			return fmt.Errorf("wanted cancellation, got %w", err)
		}
		_, err = store.GetUserByUsername(t.Context(), q, "preview")
		if !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("canceled savepoint still has the user: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentImportsResolveDuplicateToken(t *testing.T) {
	st := testStore(t)
	const count = 12
	start, done := make(chan struct{}), make(chan error, count)
	for i := range count {
		go func() {
			<-start
			suffix := fmt.Sprintf("user-%d", i)
			im := NewImporter(st, ImportOptions{})
			im.NewTokenFn = func() (string, error) { return "new-token-" + suffix, nil }
			rep, err := im.Import(t.Context(), &ExportFile{Users: []TransferUser{{
				Username: suffix, UUID: "uuid-" + suffix, SubToken: "synthetic-shared",
			}}})
			if err == nil && (rep.Created != 1 || rep.Failed != 0) {
				err = fmt.Errorf("token collision was not resolved: %+v", rep)
			}
			done <- err
		}()
	}
	close(start)
	for range count {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

func TestUpsertPreservesResolvedDuplicateToken(t *testing.T) {
	st := testStore(t)
	f := &ExportFile{Users: []TransferUser{
		{Username: "first", UUID: "uuid-first", SubToken: "token-shared"},
		{Username: "second", UUID: "uuid-second", SubToken: "token-shared"},
	}}
	rep := importTo(t, st, f, ImportOptions{Mode: ModeUpsert})
	if rep.Created != 2 || rep.Failed != 0 {
		t.Fatalf("initial import: %+v", rep)
	}
	second := mustUser(t, st, "second").SubToken
	for i := 0; i < 2; i++ {
		rep = importTo(t, st, f, ImportOptions{Mode: ModeUpsert})
		if rep.Updated != 2 || rep.Failed != 0 ||
			mustUser(t, st, "first").SubToken != "token-shared" || mustUser(t, st, "second").SubToken != second {
			t.Fatalf("repeated import changed token ownership: %+v", rep)
		}
	}
}

func TestUpsertUsesCurrentTrafficAndReset(t *testing.T) {
	for _, tt := range []struct {
		name        string
		withTraffic bool
		wantTraffic int64
	}{
		{"keep local traffic", false, 73},
		{"import traffic", true, 120},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := seedPanel(t, testStore(t))
			alice := mustUser(t, st, "alice")
			file := &ExportFile{Users: []TransferUser{{
				Username: alice.Username, UUID: alice.UUID, TrafficUsedBytes: 120, ResetStrategy: "month",
			}}}
			im := NewImporter(st, ImportOptions{Mode: ModeUpsert, WithTraffic: tt.withTraffic, ReissueTokens: true})
			im.NewTokenFn = func() (string, error) {
				// A reset and a status change finish between matching the user and saving the import.
				_, err := st.DB.ExecContext(t.Context(), `UPDATE users SET traffic_used_bytes=73, last_reset_at=900,
					status='disabled', disabled=1 WHERE id=?`, alice.ID)
				return "new-token-alice", err
			}
			report, err := im.Import(t.Context(), file)
			if err != nil || report.Updated != 1 {
				t.Fatalf("import = %+v, %v", report, err)
			}
			got := mustUser(t, st, alice.Username)
			if got.TrafficUsedBytes != tt.wantTraffic || deref(got.LastResetAt) != 900 || !got.Disabled || got.Status != store.StatusDisabled || got.SubToken != "new-token-alice" {
				t.Fatalf("import overwrote the latest local state or failed to rotate the token: %+v", got)
			}
		})
	}
}

func TestUpsertTrafficPreservesLifetimeTotal(t *testing.T) {
	st := testStore(t)
	user := &store.User{Username: "alice", UUID: "uuid-alice", SubToken: "token-alice",
		Status: store.StatusActive, ResetStrategy: "month", TrafficUsedBytes: 10, LifetimeUsedBytes: 90}
	if err := store.CreateUser(t.Context(), st.DB, user); err != nil {
		t.Fatal(err)
	}
	file := &ExportFile{Users: []TransferUser{{Username: user.Username, UUID: user.UUID, ResetStrategy: user.ResetStrategy}}}
	for _, step := range []struct {
		withTraffic bool
		imported    int64
		wantPeriod  int64
		wantTotal   int64
	}{
		{false, 500, 10, 90},
		{true, 500, 500, 500},
		{true, 500, 500, 500}, // retry
		{true, 20, 20, 500},   // import a smaller period after a reset
		{false, 900, 20, 500},
	} {
		file.Users[0].TrafficUsedBytes = step.imported
		report := importTo(t, st, file, ImportOptions{Mode: ModeUpsert, WithTraffic: step.withTraffic})
		if report.Updated != 1 {
			t.Fatalf("import: %+v", report)
		}
		got := mustUser(t, st, user.Username)
		if got.TrafficUsedBytes != step.wantPeriod || got.LifetimeUsedBytes != step.wantTotal {
			t.Fatalf("import %d with traffic=%t: period/total = %d/%d, want %d/%d", step.imported,
				step.withTraffic, got.TrafficUsedBytes, got.LifetimeUsedBytes, step.wantPeriod, step.wantTotal)
		}
	}
}

// A missing uuid or name fails that user alone; the rest import.
func TestBadRowsDoNotSinkTheImport(t *testing.T) {
	st := testStore(t)
	f := &ExportFile{Meta: ExportMeta{Format: Format, Source: SourceVynel, Users: 3}, Users: []TransferUser{
		{Username: "ok-user", UUID: "uuid-ok", Status: store.StatusActive},
		{Username: "no-uuid", Status: store.StatusActive},
		{Username: "", UUID: "uuid-nameless"},
	}}
	rep := importTo(t, st, f, ImportOptions{})
	if rep.Created != 1 || rep.Failed != 2 || len(rep.Problems) != 2 {
		t.Fatalf("%+v %v", rep, rep.Problems)
	}
	if _, err := store.GetUserByUsername(context.Background(), st.DB, "ok-user"); err != nil {
		t.Errorf("ok-user missing: %v", err)
	}
}

// Unknown group names land in the report; the user gets the rest.
func TestUnknownGroupsReported(t *testing.T) {
	st := testStore(t)
	f := &ExportFile{Meta: ExportMeta{Format: Format, Source: SourceVynel, Users: 1},
		Users: []TransferUser{{Username: "erin", UUID: "uuid-erin", Status: store.StatusActive, Groups: []string{"nowhere"}}}}
	rep := importTo(t, st, f, ImportOptions{})
	if rep.Created != 1 {
		t.Fatalf("%+v", rep)
	}
	if miss := rep.MissingGroups(); len(miss) != 1 || miss[0] != "nowhere" {
		t.Fatalf("missing groups: %v", miss)
	}
}

// The file round-trips through JSON; future formats and junk are rejected.
func TestMarshalUnmarshal(t *testing.T) {
	f := &ExportFile{Meta: ExportMeta{Format: Format, CreatedAt: 100, Source: SourceVynel, Users: 1},
		Users: []TransferUser{{Username: "finn", UUID: "uuid-finn", SubToken: "token-finn", Status: store.StatusActive, TrafficUsedBytes: 5}}}
	b, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	back, err := Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if back.Users[0].SubToken != "token-finn" || back.Users[0].TrafficUsedBytes != 5 {
		t.Fatalf("round trip: %+v", back.Users[0])
	}

	// UTF-8 BOM and string-encoded JSON (from older UI builds or Windows editors) must also decode.
	withBOM := append([]byte{0xEF, 0xBB, 0xBF}, b...)
	if got, err := Unmarshal(withBOM); err != nil || len(got.Users) != 1 || got.Users[0].Username != "finn" {
		t.Fatalf("BOM unmarshal: err=%v got=%+v", err, got)
	}
	asString, err := json.Marshal(string(withBOM))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Unmarshal(asString); err != nil || len(got.Users) != 1 || got.Users[0].Username != "finn" {
		t.Fatalf("string-encoded unmarshal: err=%v got=%+v", err, got)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "f.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Unmarshal([]byte(`{"meta":{"format":99,"source":"vynel"},"users":[{"username":"x","uuid":"u"}]}`)); err == nil {
		t.Error("future format accepted")
	}
	if _, err := Unmarshal([]byte(`{"meta":{"format":1},"users":[]}`)); err == nil {
		t.Error("empty export accepted")
	}
	for _, body := range []string{
		`{"meta":{"format":1,"source":"vynel","users":0}}`,
		`{"meta":{"format":1,"source":"vynel","users":0},"users":null}`,
	} {
		if _, err := Unmarshal([]byte(body)); err == nil {
			t.Errorf("missing users array accepted: %s", body)
		}
	}
	if _, err := Unmarshal([]byte(`{"meta":{"format":1,"source":"vynel","users":0},"users":[]}`)); err != nil {
		t.Errorf("empty users array rejected: %v", err)
	}
	if _, err := Unmarshal([]byte(`not json`)); err == nil {
		t.Error("junk accepted")
	}
}

func deref(p *int64) int64 {
	if p == nil {
		return -1
	}
	return *p
}
