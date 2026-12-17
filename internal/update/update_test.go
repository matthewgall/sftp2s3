package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// withBaseURLs points the package's api/download variables at a test server.
func withBaseURLs(t *testing.T, api, dl string) {
	t.Helper()
	oldAPI, oldDL := apiBase, downloadBase
	apiBase, downloadBase = api, dl
	t.Cleanup(func() { apiBase, downloadBase = oldAPI, oldDL })
}

func assetName() string {
	return fmt.Sprintf("%s_1.2.3_%s_%s", Repo, runtime.GOOS, runtime.GOARCH)
}

// newReleaseServer serves a latest-release JSON plus checksums.txt and a binary
// asset whose SHA-256 is recorded in the checksums file.
func newReleaseServer(t *testing.T, tag string, bin []byte, wrongSum bool) *httptest.Server {
	t.Helper()
	sum := sha256.Sum256(bin)
	g := hex.EncodeToString(sum[:])
	if wrongSum {
		g = hex.EncodeToString(make([]byte, 32))
	}
	name := assetName()
	mux := http.NewServeMux()
	srv := httptest.NewUnstartedServer(mux)
	srv.Start()
	base := srv.URL
	mux.HandleFunc("/repos/"+Owner+"/"+Repo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"tag_name":%q,"assets":[{"name":%q,"browser_download_url":%q},{"name":"checksums.txt","browser_download_url":%q}]}`,
			tag, name, base+"/assets/"+name, base+"/assets/checksums.txt")
	})
	mux.HandleFunc("/assets/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s  %s\n", g, name)
	})
	mux.HandleFunc("/assets/"+name, func(w http.ResponseWriter, r *http.Request) {
		w.Write(bin)
	})
	t.Cleanup(srv.Close)
	return srv
}

func TestLatest(t *testing.T) {
	srv := newReleaseServer(t, "v1.2.3", []byte("bin"), false)
	defer srv.Close()
	withBaseURLs(t, srv.URL, srv.URL)

	rel, err := Latest(context.Background(), srv.Client(), Owner, Repo)
	if err != nil {
		t.Fatal(err)
	}
	if rel.TagName != "v1.2.3" {
		t.Fatalf("tag=%q", rel.TagName)
	}
	if len(rel.Assets) != 2 {
		t.Fatalf("assets=%d", len(rel.Assets))
	}
}

func TestHasUpdate(t *testing.T) {
	cases := []struct {
		cur, latest string
		want        bool
	}{
		{"v1.0.0", "v1.0.1", true},
		{"1.0.0", "1.1.0", true},
		{"v1.2.0", "v1.2.0", false},
		{"v1.2.1", "v1.2.0", false},
		{"dev", "v1.0.0", false},
		{"v1.0.0", "garbage", false},
	}
	for _, c := range cases {
		if got := HasUpdate(c.cur, c.latest); got != c.want {
			t.Errorf("HasUpdate(%q,%q)=%v want %v", c.cur, c.latest, got, c.want)
		}
	}
}

func TestExpectedChecksum(t *testing.T) {
	file := []byte("deadbeef  sftp2s3_1.2.3_linux_amd64\ncafe  checksums.txt\n")
	got, err := expectedChecksum(file, "sftp2s3_1.2.3_linux_amd64")
	if err != nil || got != "deadbeef" {
		t.Fatalf("got=%q err=%v", got, err)
	}
	if _, err := expectedChecksum(file, "missing"); err == nil {
		t.Fatal("expected error for missing asset")
	}
}

func TestSelfUpdateSuccess(t *testing.T) {
	bin := []byte("new-binary-content")
	srv := newReleaseServer(t, "v9.9.9", bin, false)
	defer srv.Close()
	withBaseURLs(t, srv.URL, srv.URL)

	// The test asset download URLs point at http://REPLACED; rewrite them.

	exe := filepath.Join(t.TempDir(), "sftp2s3")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := SelfUpdate(context.Background(), srv.Client(), "v1.0.0", exe, false)
	if err != nil {
		t.Fatalf("SelfUpdate: %v", err)
	}
	if res.ToVersion != "v9.9.9" {
		t.Fatalf("to=%q", res.ToVersion)
	}
	got, _ := os.ReadFile(exe)
	if string(got) != string(bin) {
		t.Fatalf("binary not replaced: %q", got)
	}
	if fi, err := os.Stat(exe); err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("binary not executable: %v", err)
	}
	// Old binary saved for rollback.
	if _, err := os.Stat(exe + ".old"); err != nil {
		t.Fatalf("expected .old backup: %v", err)
	}
}

func TestSelfUpdateChecksumMismatch(t *testing.T) {
	srv := newReleaseServer(t, "v9.9.9", []byte("payload"), true)
	defer srv.Close()
	withBaseURLs(t, srv.URL, srv.URL)

	exe := filepath.Join(t.TempDir(), "sftp2s3")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := SelfUpdate(context.Background(), srv.Client(), "v1.0.0", exe, false)
	if err == nil {
		t.Fatal("expected checksum mismatch error")
	}
	// Original must be untouched.
	if b, _ := os.ReadFile(exe); string(b) != "old" {
		t.Fatal("binary should not be modified on checksum failure")
	}
}

func TestSelfUpdateUpToDate(t *testing.T) {
	srv := newReleaseServer(t, "v1.0.0", []byte("x"), false)
	defer srv.Close()
	withBaseURLs(t, srv.URL, srv.URL)

	exe := filepath.Join(t.TempDir(), "sftp2s3")
	os.WriteFile(exe, []byte("old"), 0o755)
	if _, err := SelfUpdate(context.Background(), srv.Client(), "v1.0.0", exe, false); err != ErrUpToDate {
		t.Fatalf("expected ErrUpToDate, got %v", err)
	}
	// Force overrides the up-to-date guard.
	if _, err := SelfUpdate(context.Background(), srv.Client(), "v1.0.0", exe, true); err != nil {
		t.Fatalf("force install failed: %v", err)
	}
}

func TestSelfUpdateUnwritable(t *testing.T) {
	srv := newReleaseServer(t, "v9.9.9", []byte("payload"), false)
	defer srv.Close()
	withBaseURLs(t, srv.URL, srv.URL)

	// A directory that does not exist makes the atomic temp-file create fail for
	// any uid (unlike chmod, which root ignores).
	exe := filepath.Join(t.TempDir(), "missing-dir", "sftp2s3")
	if _, err := SelfUpdate(context.Background(), srv.Client(), "v1.0.0", exe, false); err == nil {
		t.Fatal("expected error writing to non-existent dir")
	}
}

func TestNormalizeVersion(t *testing.T) {
	if normalizeVersion("") != "" {
		t.Fatal("empty should stay empty")
	}
	if normalizeVersion("1.2.3") != "v1.2.3" {
		t.Fatal("should add v prefix")
	}
	if normalizeVersion("v1.2.3") != "v1.2.3" {
		t.Fatal("should keep v prefix")
	}
	if normalizeVersion("  1.2.3 ") != "v1.2.3" {
		t.Fatal("should trim spaces")
	}
}

func TestLatestBadStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	withBaseURLs(t, srv.URL, srv.URL)
	_, err := Latest(context.Background(), srv.Client(), Owner, Repo)
	if err == nil {
		t.Fatal("expected error for non-200 status")
	}
}

func TestAssetForRelease(t *testing.T) {
	// No matching binary asset.
	rel := &Release{TagName: "v1.0.0", Assets: []Asset{{Name: "checksums.txt"}}}
	if _, _, err := assetForRelease(rel); err == nil {
		t.Fatal("expected error when binary asset missing")
	}
	// Binary present but no checksums.txt.
	rel2 := &Release{TagName: "v1.0.0", Assets: []Asset{{Name: assetName()}}}
	if _, _, err := assetForRelease(rel2); err == nil {
		t.Fatal("expected error when checksums.txt missing")
	}
	// Both present.
	rel3 := &Release{TagName: "v1.0.0", Assets: []Asset{{Name: assetName()}, {Name: "checksums.txt"}}}
	bin, sum, err := assetForRelease(rel3)
	if err != nil || bin == nil || sum == nil {
		t.Fatalf("expected both assets, got bin=%v sum=%v err=%v", bin, sum, err)
	}
}

func TestReplaceExecutable(t *testing.T) {
	target := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := replaceExecutable(target, []byte("newcontent")); err != nil {
		t.Fatalf("replace: %v", err)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "newcontent" {
		t.Fatalf("content=%q", got)
	}
	if fi, err := os.Stat(target); err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("not executable: %v", err)
	}
	if _, err := os.Stat(target + ".old"); err != nil {
		t.Fatalf("expected rollback backup: %v", err)
	}
}

func TestSelfUpdateDownloadFailure(t *testing.T) {
	// Latest + checksums succeed, but the binary download 404s.
	name := assetName()
	mux := http.NewServeMux()
	srv := httptest.NewUnstartedServer(mux)
	srv.Start()
	defer srv.Close()
	base := srv.URL
	mux.HandleFunc("/repos/"+Owner+"/"+Repo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"tag_name":"v9.9.9","assets":[{"name":%q,"browser_download_url":%q},{"name":"checksums.txt","browser_download_url":%q}]}`,
			name, base+"/assets/"+name, base+"/assets/checksums.txt")
	})
	mux.HandleFunc("/assets/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef  %s\n", name)
	})
	// /assets/<name> intentionally 404s (default handler).
	withBaseURLs(t, base, base)

	exe := filepath.Join(t.TempDir(), "sftp2s3")
	if _, err := SelfUpdate(context.Background(), srv.Client(), "v1.0.0", exe, false); err == nil {
		t.Fatal("expected error when binary download fails")
	}
}

func TestExpectedChecksumStarPrefix(t *testing.T) {
	file := []byte("\n\nabc123  *sftp2s3_1.0.0_linux_amd64\n")
	got, err := expectedChecksum(file, "sftp2s3_1.0.0_linux_amd64")
	if err != nil || got != "abc123" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestLatestNoTag(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"assets":[]}`))
	}))
	defer srv.Close()
	withBaseURLs(t, srv.URL, srv.URL)
	if _, err := Latest(context.Background(), srv.Client(), Owner, Repo); err == nil {
		t.Fatal("expected error for release with no tag name")
	}
}

func TestLatestBadJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`not json`))
	}))
	defer srv.Close()
	withBaseURLs(t, srv.URL, srv.URL)
	if _, err := Latest(context.Background(), srv.Client(), Owner, Repo); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestSelfUpdateChecksumsURLFallback(t *testing.T) {
	// checksums.txt asset has an empty download URL, so SelfUpdate must build
	// the fallback <downloadBase>/<owner>/<repo>/releases/download/<tag>/checksums.txt.
	bin := []byte("payload")
	sum := sha256.Sum256(bin)
	name := assetName()
	mux := http.NewServeMux()
	srv := httptest.NewUnstartedServer(mux)
	srv.Start()
	defer srv.Close()
	base := srv.URL
	tag := "v9.9.9"
	mux.HandleFunc("/repos/"+Owner+"/"+Repo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"tag_name":%q,"assets":[{"name":%q,"browser_download_url":%q},{"name":"checksums.txt","browser_download_url":""}]}`,
			tag, name, base+"/assets/"+name)
	})
	mux.HandleFunc("/"+Owner+"/"+Repo+"/releases/download/"+tag+"/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%x  %s\n", sum, name)
	})
	mux.HandleFunc("/assets/"+name, func(w http.ResponseWriter, r *http.Request) { w.Write(bin) })
	withBaseURLs(t, base, base)

	exe := filepath.Join(t.TempDir(), "sftp2s3")
	os.WriteFile(exe, []byte("old"), 0o755)
	if _, err := SelfUpdate(context.Background(), srv.Client(), "v1.0.0", exe, false); err != nil {
		t.Fatalf("SelfUpdate via fallback: %v", err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "payload" {
		t.Fatalf("binary not updated: %q", b)
	}
}

func TestAssetSuffixes(t *testing.T) {
	if got := assetSuffixes("linux", "amd64"); len(got) != 1 || got[0] != "_linux_amd64" {
		t.Fatalf("amd64 suffixes=%v", got)
	}
	arm := assetSuffixes("linux", "arm")
	if len(arm) != 3 || arm[0] != "_linux_armv7" || arm[1] != "_linux_armv6" || arm[2] != "_linux_arm" {
		t.Fatalf("arm suffixes=%v", arm)
	}
}

func TestAssetForReleaseArmVariants(t *testing.T) {
	rel := &Release{TagName: "v1.0.0", Assets: []Asset{
		{Name: "sftp2s3_1.0.0_linux_armv6"},
		{Name: "sftp2s3_1.0.0_linux_armv7"},
		{Name: "checksums.txt"},
	}}
	// On a 32-bit arm host the highest variant (v7) is preferred.
	bin, sum, err := pickAsset(rel, "linux", "arm")
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if bin == nil || bin.Name != "sftp2s3_1.0.0_linux_armv7" {
		t.Fatalf("expected armv7, got %v", bin)
	}
	if sum == nil {
		t.Fatal("expected checksums asset")
	}
	// A non-arm host (e.g. amd64) finds no matching arm asset.
	if _, _, err := pickAsset(rel, "linux", "amd64"); err == nil {
		t.Fatal("expected no asset for linux/amd64 in an arm-only release")
	}
	// riscv64 + darwin/arm64 resolve exactly.
	rel2 := &Release{TagName: "v1.0.0", Assets: []Asset{
		{Name: "sftp2s3_1.0.0_linux_riscv64"},
		{Name: "sftp2s3_1.0.0_darwin_arm64"},
		{Name: "checksums.txt"},
	}}
	if b, _, err := pickAsset(rel2, "linux", "riscv64"); err != nil || b.Name != "sftp2s3_1.0.0_linux_riscv64" {
		t.Fatalf("riscv64 match failed: %v", err)
	}
	if b, _, err := pickAsset(rel2, "darwin", "arm64"); err != nil || b.Name != "sftp2s3_1.0.0_darwin_arm64" {
		t.Fatalf("darwin/arm64 match failed: %v", err)
	}
}
