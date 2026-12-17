package main

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matthewgall/sftp2s3/internal/config"
	"github.com/matthewgall/sftp2s3/internal/metrics"
	"github.com/matthewgall/sftp2s3/internal/server"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func TestBuildServerState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("list-type") == "2" {
			w.Header().Set("Content-Type", "application/xml")
			w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Name>testbucket</Name>
  <Prefix></Prefix>
  <MaxKeys>1</MaxKeys>
  <IsTruncated>false</IsTruncated>
  <KeyCount>0</KeyCount>
</ListBucketResult>`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	dir := t.TempDir()
	hostKeyPath := filepath.Join(dir, "host_key")
	cfgPath := filepath.Join(dir, "config.yaml")
	cfgData := fmt.Sprintf(`server:
  host: 127.0.0.1
  port: 2222
  host_key: %s
backends:
  - name: primary
    bucket: testbucket
    region: us-east-1
    endpoint_url: %s
    use_path_style: true
    access_key_id: ${TEST_AK}
    secret_access_key: ${TEST_SK}
users:
  - username: alice
    password: secret
`, hostKeyPath, srv.URL)

	if err := os.WriteFile(cfgPath, []byte(cfgData), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_AK", "ak")
	t.Setenv("TEST_SK", "sk")

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	state, err := server.BuildState(cfg, metrics.NewMetrics(prometheus.NewRegistry()))
	if err != nil {
		t.Fatalf("build server state: %v", err)
	}
	if state == nil {
		t.Fatal("expected non-nil state")
	}
}

func TestBuildServerStateNoBackends(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.HostKey = filepath.Join(t.TempDir(), "host_key")
	cfg.Server.HostKeyType = "ed25519"
	cfg.Server.LogLevel = "info"
	cfg.Server.LogFormat = "text"
	cfg.Users = []config.UserConfig{{
		Username: "alice",
		Password: "secret",
	}}

	state, err := server.BuildState(cfg, metrics.NewMetrics(prometheus.NewRegistry()))
	if err != nil {
		t.Fatalf("build server state: %v", err)
	}
	if state == nil {
		t.Fatal("expected non-nil state")
	}
}

func TestBuildServerStateHostKeyError(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.HostKey = t.TempDir() // directory is not a valid host key path
	cfg.Server.LogLevel = "info"
	cfg.Server.LogFormat = "text"

	_, err := server.BuildState(cfg, metrics.NewMetrics(prometheus.NewRegistry()))
	if err == nil {
		t.Fatal("expected host key error")
	}
}

func TestBuildServerStateVFSInitError(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.HostKey = filepath.Join(t.TempDir(), "host_key")
	cfg.Server.LogLevel = "info"
	cfg.Server.LogFormat = "text"
	cfg.Backends = []config.BackendConfig{{
		Name:    "bad",
		Bucket:  "bucket",
		Region:  "us-east-1",
		Timeout: "not-a-duration",
	}}
	cfg.Users = []config.UserConfig{{
		Username: "alice",
		Password: "secret",
	}}

	_, err := server.BuildState(cfg, metrics.NewMetrics(prometheus.NewRegistry()))
	if err == nil {
		t.Fatal("expected vfs init error")
	}
}

func TestBuildServerStateBackendValidationError(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.HostKey = filepath.Join(t.TempDir(), "host_key")
	cfg.Server.HostKeyType = "ed25519"
	cfg.Server.LogLevel = "info"
	cfg.Server.LogFormat = "text"
	cfg.Backends = []config.BackendConfig{{
		Name:            "primary",
		Bucket:          "bucket",
		Region:          "us-east-1",
		EndpointURL:     "http://s3mock",
		UsePathStyle:    true,
		AccessKeyID:     "ak",
		SecretAccessKey: "sk",
	}}
	cfg.Users = []config.UserConfig{{
		Username: "alice",
		Password: "secret",
	}}

	_, err := server.BuildState(cfg, metrics.NewMetrics(prometheus.NewRegistry()))
	if err == nil {
		t.Fatal("expected backend validation error")
	}
}

func TestBuildServerStateSSHConfigError(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.HostKey = filepath.Join(t.TempDir(), "host_key")
	cfg.Server.LogLevel = "info"
	cfg.Server.LogFormat = "text"
	cfg.Backends = []config.BackendConfig{{
		Name:            "primary",
		Bucket:          "bucket",
		Region:          "us-east-1",
		EndpointURL:     "http://s3mock",
		UsePathStyle:    true,
		AccessKeyID:     "ak",
		SecretAccessKey: "sk",
	}}
	cfg.Users = []config.UserConfig{{
		Username:       "alice",
		AuthorizedKeys: []string{"not-a-key"},
	}}

	_, err := server.BuildState(cfg, metrics.NewMetrics(prometheus.NewRegistry()))
	if err == nil {
		t.Fatal("expected ssh config error")
	}
}

func TestRequireRecklessEnv(t *testing.T) {
	name := "SFTP2S3_TEST_RECKLESS_ENV"
	t.Setenv(name, "")
	if err := requireRecklessEnv(name); err == nil {
		t.Fatal("expected error when env var is missing")
	}
	t.Setenv(name, "yes")
	if err := requireRecklessEnv(name); err != nil {
		t.Fatalf("expected no error when env var is set: %v", err)
	}
}

func TestInitLogger(t *testing.T) {
	tests := []struct {
		level  string
		format string
	}{
		{"debug", "text"},
		{"info", "json"},
		{"warn", "text"},
		{"error", "json"},
		{"unknown", "text"},
	}
	for _, tt := range tests {
		logger := initLogger(tt.level, tt.format)
		if logger == nil {
			t.Fatalf("initLogger(%q, %q) returned nil", tt.level, tt.format)
		}
		if logger.Enabled(nil, slog.LevelInfo) && tt.level == "error" {
			t.Fatalf("expected info to be disabled for error level")
		}
	}
}

func TestRunVersion(t *testing.T) {
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	code := run([]string{"sftp2s3", "-version"}, nil)
	_ = w.Close()
	os.Stdout = oldStdout

	if code != 0 {
		t.Fatalf("expected exit 0, got %d", code)
	}
	out, _ := io.ReadAll(r)
	if !strings.Contains(string(out), "sftp2s3") {
		t.Fatalf("expected version output, got %q", out)
	}
}

func TestRunInvalidFlag(t *testing.T) {
	code := run([]string{"sftp2s3", "-not-a-real-flag"}, nil)
	if code != 1 {
		t.Fatalf("expected exit 1, got %d", code)
	}
}

func TestRunInsecureLogPasswordsRequiresEnv(t *testing.T) {
	t.Setenv("SFTP2S3_I_AM_RECKLESSLY_LEAKING_PASSWORDS", "")
	code := run([]string{"sftp2s3", "--insecure-log-passwords", "-version"}, nil)
	if code != 1 {
		t.Fatalf("expected exit 1 without acknowledgement env, got %d", code)
	}
}

func TestRunInsecureLogPasswordsWithEnv(t *testing.T) {
	t.Setenv("SFTP2S3_I_AM_RECKLESSLY_LEAKING_PASSWORDS", "1")
	code := run([]string{"sftp2s3", "--insecure-log-passwords", "-version"}, nil)
	if code != 0 {
		t.Fatalf("expected exit 0 with acknowledgement env, got %d", code)
	}
}

func TestRunHashAndVerifyPassword(t *testing.T) {
	dir := t.TempDir()
	hashFile := filepath.Join(dir, "hash.txt")

	stdinR, stdinW, _ := os.Pipe()
	go func() { _, _ = stdinW.WriteString("testpass\n"); _ = stdinW.Close() }()

	code := run([]string{"sftp2s3", "-hash-password", "-hash-password-output", hashFile}, stdinR)
	if code != 0 {
		t.Fatalf("hash-password exit code: %d", code)
	}
	if _, err := os.Stat(hashFile); err != nil {
		t.Fatalf("hash file not created: %v", err)
	}

	hash, err := os.ReadFile(hashFile)
	if err != nil {
		t.Fatal(err)
	}

	stdinR2, stdinW2, _ := os.Pipe()
	go func() { _, _ = stdinW2.WriteString("testpass\n"); _ = stdinW2.Close() }()
	code = run([]string{"sftp2s3", "-verify-password", string(hash)}, stdinR2)
	if code != 0 {
		t.Fatalf("verify-password (match) exit code: %d", code)
	}

	stdinR3, stdinW3, _ := os.Pipe()
	go func() { _, _ = stdinW3.WriteString("wrongpass\n"); _ = stdinW3.Close() }()
	code = run([]string{"sftp2s3", "-verify-password", string(hash)}, stdinR3)
	if code != 0 {
		t.Fatalf("verify-password (mismatch) exit code: %d", code)
	}
}

func TestRunHashPasswordEmptyInput(t *testing.T) {
	dir := t.TempDir()
	hashFile := filepath.Join(dir, "empty.txt")
	stdinR, stdinW, _ := os.Pipe()
	_ = stdinW.Close()
	code := run([]string{"sftp2s3", "-hash-password", "-hash-password-output", hashFile}, stdinR)
	if code != 1 {
		t.Fatalf("expected exit 1 for empty password, got %d", code)
	}
}

func TestRunLoadConfigFailure(t *testing.T) {
	code := run([]string{"sftp2s3", "-c", "/nonexistent/config.yaml"}, nil)
	if code != 1 {
		t.Fatalf("expected exit 1 for missing config, got %d", code)
	}
}

func TestRunInvalidServerDurations(t *testing.T) {
	dir := t.TempDir()

	badHealth := filepath.Join(dir, "bad_health.yaml")
	os.WriteFile(badHealth, []byte(`
server:
  host_key: /dev/null
  backend_health_interval: not-a-duration
users:
  - username: alice
    password: secret
`), 0600)
	if code := run([]string{"sftp2s3", "-c", badHealth}, nil); code != 1 {
		t.Fatalf("bad health interval: expected exit 1, got %d", code)
	}

	badShutdown := filepath.Join(dir, "bad_shutdown.yaml")
	os.WriteFile(badShutdown, []byte(`
server:
  host_key: /dev/null
  shutdown_timeout: not-a-duration
users:
  - username: alice
    password: secret
`), 0600)
	if code := run([]string{"sftp2s3", "-c", badShutdown}, nil); code != 1 {
		t.Fatalf("bad shutdown timeout: expected exit 1, got %d", code)
	}
}

func TestRunningInContainer(t *testing.T) {
	// On a normal dev/CI host this should be false; we only assert it does not
	// panic and returns a deterministic boolean.
	_ = runningInContainer()
}

func TestStartUpdateCheckDisabled(t *testing.T) {
	// When disabled, startUpdateCheck must not spawn a goroutine or reach the
	// network. This verifies the early-return branch under goleak.
	t.Setenv("SFTP2S3_DISABLE_UPDATE_CHECK", "1")
	startUpdateCheck(t.Context(), "v1.0.0")
}

func TestRunValidateConfig(t *testing.T) {
	// Missing file -> exit 1.
	if code := run([]string{"sftp2s3", "-validate-config", "-c", "/nonexistent.yaml"}, nil); code != 1 {
		t.Fatalf("expected 1 for missing config, got %d", code)
	}

	// Valid config (mocked reachable backend) -> exit 0.
	srv := s3OKServer(t)
	defer srv.Close()
	dir := t.TempDir()
	hostKey := filepath.Join(dir, "host_key")
	cfgPath := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfgPath, []byte(fmt.Sprintf(`server:
  host_key: %s
backends:
  - name: primary
    bucket: testbucket
    region: us-east-1
    endpoint_url: %s
    use_path_style: true
    access_key_id: ak
    secret_access_key: sk
users:
  - username: alice
    password_hash: "$2a$10$OHesdVg9R.GQVTaBzy.qS.hBkDE4P2li81yE.yk.F8Aj0XAvvbg5u"
`, hostKey, srv.URL)), 0600)

	if code := run([]string{"sftp2s3", "-validate-config", "-c", cfgPath}, nil); code != 0 {
		t.Fatalf("expected 0 for valid config, got %d", code)
	}
}

// s3OKServer returns an httptest server that answers a ListObjectsV2 probe with
// an empty result, so backend validation succeeds.
func s3OKServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>testbucket</Name><IsTruncated>false</IsTruncated></ListBucketResult>`))
	}))
}
