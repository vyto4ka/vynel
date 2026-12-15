package backup

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

type geoTransport func(*http.Request) (*http.Response, error)

func (f geoTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRestoreGeoChecksFileHashAndRefetches(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	geo := filepath.Join(dir, "geo")
	const name = "sample.dat"
	path := filepath.Join(geo, name)
	db := filepath.Join(dir, "panel.db")
	st, err := store.Open(ctx, db)
	check(err)
	t.Cleanup(func() { _ = st.Close() })
	s := service.New(st)
	check(s.EnsureDefaults(ctx))
	check(s.InitGeoStore(geo, ""))

	// Both serialized GeoSiteLists have the same size, with a different category and domain.
	original := []byte("\x0a\x0a\x0a\x02AA\x12\x04\x12\x02aa")
	updated := []byte("\x0a\x0a\x0a\x02BB\x12\x04\x12\x02bb")
	originalSHA := fmt.Sprintf("%x", sha256.Sum256(original))
	updatedSHA := fmt.Sprintf("%x", sha256.Sum256(updated))
	check(os.WriteFile(path, original, 0o600))
	check(store.CreateGeoFile(ctx, st.DB, &store.GeoFile{
		Name: name, Title: "Geo", Kind: "geosite", SHA256: originalSHA,
		SizeBytes: int64(len(original)), SourceURL: "https://example.invalid/sample.dat", Enabled: true,
	}))
	var buf bytes.Buffer
	_, err = Create(ctx, st, dir, "test", &buf)
	check(err)
	check(st.Close())
	archive := filepath.Join(dir, "copy.tar.gz")
	check(os.WriteFile(archive, buf.Bytes(), 0o600))
	check(os.WriteFile(path, updated, 0o600))
	_, _, err = Restore(archive, dir, "")
	check(err)
	restored, err := store.Open(ctx, db)
	check(err)
	defer restored.Close()
	s = service.New(restored)
	check(s.InitGeoStore(geo, ""))

	sourceUp := false
	attempts := 0
	s.Geo.Client = &http.Client{Transport: geoTransport(func(*http.Request) (*http.Response, error) {
		attempts++
		if !sourceUp {
			return nil, errors.New("source unavailable")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(updated))}, nil
	})}
	s.EnsureGeoFiles(ctx)
	gf, err := store.GetGeoFileByName(ctx, restored.DB, name)
	check(err)
	if attempts != 1 || gf.SHA256 != originalSHA || gf.LastError == "" {
		t.Fatalf("offline recovery: calls=%d, file=%+v", attempts, gf)
	}
	for _, sha := range []string{"", originalSHA} {
		rc, _, err := s.OpenGeoAsset(ctx, name, sha)
		if rc != nil {
			rc.Close()
		}
		if err == nil {
			t.Fatalf("served stale bytes for SHA %q with the source unavailable", sha)
		}
	}

	sourceUp = true
	s.EnsureGeoFiles(ctx)
	s.EnsureGeoFiles(ctx) // A matching file needs no further network requests.
	gf, err = store.GetGeoFileByName(ctx, restored.DB, name)
	check(err)
	if attempts != 2 || gf.SHA256 != updatedSHA || gf.LastError != "" || gf.CategoriesCount != 1 {
		t.Fatalf("online recovery: calls=%d, file=%+v", attempts, gf)
	}
	rc, size, err := s.OpenGeoAsset(ctx, name, updatedSHA)
	check(err)
	defer rc.Close()
	sent, err := io.ReadAll(rc)
	check(err)
	if size != int64(len(updated)) || !bytes.Equal(sent, updated) {
		t.Fatalf("approved asset size=%d, content=%x", size, sent)
	}
}
