// Package update implements self-update from GitHub Releases. It fetches the
// latest release for a fixed owner/repo, resolves the asset matching the
// running GOOS/GOARCH, verifies its SHA-256 against the release checksums.txt,
// and atomically replaces the current executable.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// Owner and Repo identify the GitHub project releases are published to.
const (
	Owner = "matthewgall"
	Repo  = "sftp2s3"
)

// ErrUpToDate is returned when the running version is already the latest.
var ErrUpToDate = errors.New("already up to date")

// apiBase and downloadBase are variables so tests can point at an httptest
// server instead of the real GitHub API.
var (
	apiBase      = "https://api.github.com"
	downloadBase = "https://github.com"
)

// Asset is a release asset as returned by the GitHub Releases API.
type Asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// Release is the subset of a GitHub release we care about.
type Release struct {
	TagName string  `json:"tag_name"`
	Assets  []Asset `json:"assets"`
}

// normalizeVersion ensures a "v"-prefixed semver, tolerating values injected via
// -ldflags that may or may not include the prefix.
func normalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if !strings.HasPrefix(v, "v") {
		return "v" + v
	}
	return v
}

// Latest queries the GitHub Releases API for the latest release of owner/repo.
func Latest(ctx context.Context, client *http.Client, owner, repo string) (*Release, error) {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	url := fmt.Sprintf("%s/repos/%s/%s/releases/latest", apiBase, owner, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "sftp2s3-selfupdate")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch release: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github api returned status %d", resp.StatusCode)
	}
	var rel Release
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("parse release: %w", err)
	}
	if rel.TagName == "" {
		return nil, errors.New("release has no tag name")
	}
	return &rel, nil
}

// HasUpdate reports whether the latest release is newer than current, using
// semver ordering. It returns false for non-semver values like "dev".
func HasUpdate(current, latest string) bool {
	c := normalizeVersion(current)
	l := normalizeVersion(latest)
	if !semver.IsValid(c) || !semver.IsValid(l) {
		return false
	}
	return semver.Compare(c, l) < 0
}

// assetForRelease finds the release asset matching GOOS/GOARCH and the separate
// checksums.txt asset for the running GOOS/GOARCH.
func assetForRelease(rel *Release) (bin, checksums *Asset, err error) {
	return pickAsset(rel, runtime.GOOS, runtime.GOARCH)
}

// pickAsset resolves the release binary + checksums assets for a specific
// GOOS/GOARCH pair (exposed separately from assetForRelease for testing).
func pickAsset(rel *Release, goos, goarch string) (bin, checksums *Asset, err error) {
	suffixes := assetSuffixes(goos, goarch)
	for i := range rel.Assets {
		if rel.Assets[i].Name == "checksums.txt" {
			checksums = &rel.Assets[i]
			break
		}
	}
	// Scan suffixes in priority order so the best match wins regardless of the
	// order assets appear in (e.g. prefer armv7 over armv6).
	for _, suf := range suffixes {
		for i := range rel.Assets {
			a := &rel.Assets[i]
			if strings.HasPrefix(a.Name, Repo+"_") && strings.HasSuffix(a.Name, suf) {
				bin = a
				break
			}
		}
		if bin != nil {
			break
		}
	}
	if bin == nil {
		return nil, nil, fmt.Errorf("no release asset for %s/%s", goos, goarch)
	}
	if checksums == nil {
		return nil, nil, errors.New("release is missing checksums.txt")
	}
	return bin, checksums, nil
}

// assetSuffixes returns the accepted release-asset name suffixes for a
// GOOS/GOARCH pair. GoReleaser encodes 32-bit ARM as "armv6"/"armv7" while the
// Go runtime reports GOARCH=arm, so both variant suffixes are accepted for arm
// (higher variants first, preferring v7). All other architectures match exactly.
func assetSuffixes(goos, goarch string) []string {
	base := "_" + goos + "_" + goarch
	if goarch == "arm" {
		return []string{base + "v7", base + "v6", base}
	}
	return []string{base}
}

// fetch downloads a URL fully into memory. GitHub release assets are small
// (a single static binary), so buffering is acceptable and lets us verify the
// checksum before writing anything to disk.
func fetch(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "sftp2s3-selfupdate")
	// Follow the redirect to the CDN, but never leave api.github.com/github.com.
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: status %d", url, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 256<<20))
}

// expectedChecksum parses checksums.txt (sha256sum format) for the given asset
// name.
func expectedChecksum(sumFile []byte, assetName string) (string, error) {
	for _, line := range strings.Split(string(sumFile), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		// sha256sum uses "hash  name" (two spaces) or "hash *name".
		name := strings.TrimPrefix(fields[1], "*")
		if name == assetName {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("checksum for %s not found", assetName)
}

// UpdateResult describes the outcome of a successful self-update.
type UpdateResult struct {
	FromVersion string
	ToVersion   string
	AssetName   string
	OldPath     string
}

// SelfUpdate fetches the latest release, verifies and atomically replaces the
// current executable. executablePath is the path of the running binary; it must
// be writable (the process updates in place). Returns ErrUpToDate when there is
// nothing newer to install, unless force is set.
func SelfUpdate(ctx context.Context, client *http.Client, current, executablePath string, force bool) (*UpdateResult, error) {
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	rel, err := Latest(ctx, client, Owner, Repo)
	if err != nil {
		return nil, err
	}
	if !force && !HasUpdate(current, rel.TagName) {
		return nil, ErrUpToDate
	}
	bin, checksums, err := assetForRelease(rel)
	if err != nil {
		return nil, err
	}

	// Prefer the asset download URL (redirects to objects.githubusercontent.com).
	sumURL := checksums.BrowserDownloadURL
	if sumURL == "" {
		sumURL = fmt.Sprintf("%s/%s/%s/releases/download/%s/checksums.txt", downloadBase, Owner, Repo, rel.TagName)
	}
	sumData, err := fetch(ctx, client, sumURL)
	if err != nil {
		return nil, fmt.Errorf("fetch checksums: %w", err)
	}
	want, err := expectedChecksum(sumData, bin.Name)
	if err != nil {
		return nil, err
	}

	binData, err := fetch(ctx, client, bin.BrowserDownloadURL)
	if err != nil {
		return nil, fmt.Errorf("fetch binary: %w", err)
	}
	sum := sha256.Sum256(binData)
	if got := hex.EncodeToString(sum[:]); !strings.EqualFold(got, want) {
		return nil, fmt.Errorf("checksum mismatch for %s: got %s want %s", bin.Name, got, want)
	}

	if err := replaceExecutable(executablePath, binData); err != nil {
		return nil, fmt.Errorf("install update: %w", err)
	}
	return &UpdateResult{
		FromVersion: normalizeVersion(current),
		ToVersion:   normalizeVersion(rel.TagName),
		AssetName:   bin.Name,
		OldPath:     executablePath + ".old",
	}, nil
}

// replaceExecutable writes data to a temp file in the same directory as target,
// then renames it over target. Renaming over a running executable on Unix is
// safe: the running process keeps the old inode until it exits. Any previous
// target is preserved as target+".old" for manual rollback.
func replaceExecutable(target string, data []byte) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".sftp2s3-update-*")
	if err != nil {
		return fmt.Errorf("create temp in %s (is it writable?): %w", dir, err)
	}
	tmpName := tmp.Name()
	defer func() {
		tmp.Close()
		os.Remove(tmpName)
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return err
	}
	// Best-effort backup of the current binary for rollback; ignore if absent.
	if _, err := os.Stat(target); err == nil {
		_ = os.Rename(target, target+".old")
	}
	if err := os.Rename(tmpName, target); err != nil {
		// Attempt to restore the backup so we never leave the target missing.
		_ = os.Rename(target+".old", target)
		return fmt.Errorf("atomic replace: %w", err)
	}
	// Ownership may have been lost when running as root for a dedicated user;
	// leave the file mode 0755 (world-executable) which is fine for a binary.
	return nil
}
