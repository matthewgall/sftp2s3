// Package config parses and validates the sftp2s3 YAML configuration.
package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/bcrypt"
	"gopkg.in/yaml.v3"

	"github.com/matthewgall/sftp2s3/internal/netpolicy"
)

const (
	defaultHost        = "0.0.0.0"
	defaultPort        = 2222
	defaultHostKey     = "host_ed25519_key"
	defaultHostKeyType = "ed25519"
	defaultRegion      = "us-east-1"
	defaultPartSize    = 8 * 1024 * 1024
)

// Config is the top-level application configuration.
type Config struct {
	Server struct {
		Host                    string             `yaml:"host"`
		Port                    int                `yaml:"port"`
		HostKey                 string             `yaml:"host_key"`
		HostKeyType             string             `yaml:"host_key_type"`
		HostKeys                []string           `yaml:"host_keys"`
		LogLevel                string             `yaml:"log_level"`
		LogFormat               string             `yaml:"log_format"`
		ShutdownTimeout         string             `yaml:"shutdown_timeout"`
		MetricsAddr             string             `yaml:"metrics_addr"`
		MetricsCertFile         string             `yaml:"metrics_cert_file"`
		MetricsKeyFile          string             `yaml:"metrics_key_file"`
		MetricsToken            string             `yaml:"metrics_token"`
		WebhookURL              string             `yaml:"webhook_url"`
		WebhookToken            string             `yaml:"webhook_token"`
		CacheDir                string             `yaml:"cache_dir"`
		BackendHealthInterval   string             `yaml:"backend_health_interval"`
		AuthFailures            AuthFailuresConfig `yaml:"auth_failures"`
		MaxReadSize             int64              `yaml:"max_read_size"`
		MaxFileSize             int64              `yaml:"max_file_size"`
		MaxConnectionsPerSecond int                `yaml:"max_connections_per_second"`
		AllowNetworks           []string           `yaml:"allow_networks"`
		BaseDir                 string             `yaml:"base_dir"`
	} `yaml:"server"`
	Users    []UserConfig    `yaml:"users"`
	Backends []BackendConfig `yaml:"backends"`
}

// AuthFailuresConfig configures the per-IP auth failure tarpit. Empty fields
// use sensible defaults.
type AuthFailuresConfig struct {
	MaxAttempts   int    `yaml:"max_attempts"`
	Window        string `yaml:"window"`
	BlockDuration string `yaml:"block_duration"`
	TarpitDelay   string `yaml:"tarpit_delay"`
	StateFile     string `yaml:"state_file"`
	SaveInterval  string `yaml:"save_interval"`
}

// SSHIDConfig configures dynamic authorized-key lookup via sshid.io.
type SSHIDConfig struct {
	Username   string   `yaml:"username"`
	Algorithms []string `yaml:"algorithms"`
	CacheDir   string   `yaml:"cache_dir"`
}

// UserConfig defines a single SFTP user and their restrictions.
type UserConfig struct {
	Username             string            `yaml:"username"`
	Password             string            `yaml:"password"`
	PasswordHash         string            `yaml:"password_hash"`
	Backends             []string          `yaml:"backends"`
	AuthorizedKeys       []string          `yaml:"authorized_keys"`
	Prefix               string            `yaml:"prefix"`
	BackendPrefixes      map[string]string `yaml:"backend_prefixes"`
	Permissions          []string          `yaml:"permissions"`
	SSHID                *SSHIDConfig      `yaml:"sshid"`
	MaxConnections       int               `yaml:"max_connections"`
	RateLimitBytesPerSec int64             `yaml:"rate_limit_bytes_per_sec"`
	MaxFileSize          int64             `yaml:"max_file_size"`
	MaxReadSize          int64             `yaml:"max_read_size"`
	AllowNetworks        []string          `yaml:"allow_networks"`
}

// BackendConfig defines an S3-compatible backend.
type BackendConfig struct {
	Name            string `yaml:"name"`
	EndpointURL     string `yaml:"endpoint_url"`
	Region          string `yaml:"region"`
	AccessKeyID     string `yaml:"access_key_id"`
	SecretAccessKey string `yaml:"secret_access_key"`
	Bucket          string `yaml:"bucket"`
	Prefix          string `yaml:"prefix"`
	UsePathStyle    bool   `yaml:"use_path_style"`
	PathStyleLegacy bool   `yaml:"path_style"`
	PartSize        int64  `yaml:"part_size"`
	Timeout         string `yaml:"timeout"`
}

// Load reads and parses the YAML config file, substitutes environment
// variables, and applies defaults for missing fields.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b, err = envSubstitute(b)
	if err != nil {
		return nil, fmt.Errorf("env substitution: %w", err)
	}
	var cfg Config
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return nil, err
	}
	if cfg.Server.Host == "" {
		cfg.Server.Host = defaultHost
	}
	if cfg.Server.Port == 0 {
		cfg.Server.Port = defaultPort
	}
	if cfg.Server.HostKey == "" {
		cfg.Server.HostKey = defaultHostKey
	}
	if cfg.Server.HostKeyType == "" {
		cfg.Server.HostKeyType = defaultHostKeyType
	}
	if cfg.Server.HostKeyType != "ed25519" && cfg.Server.HostKeyType != "rsa" && cfg.Server.HostKeyType != "ecdsa" {
		return nil, fmt.Errorf("invalid host_key_type %q (must be ed25519, rsa, or ecdsa)", cfg.Server.HostKeyType)
	}
	if cfg.Server.LogLevel == "" {
		cfg.Server.LogLevel = "info"
	}
	if cfg.Server.LogFormat == "" {
		cfg.Server.LogFormat = "text"
	}
	if len(cfg.Users) == 0 {
		return nil, fmt.Errorf("at least one user must be configured")
	}
	for i, u := range cfg.Users {
		if u.Username == "" {
			return nil, fmt.Errorf("user %d: username is required", i)
		}
		hasPassword := u.Password != ""
		hasPasswordHash := u.PasswordHash != ""
		hasKeys := len(u.AuthorizedKeys) > 0
		hasSSHID := u.SSHID != nil && u.SSHID.Username != ""
		if !hasPassword && !hasPasswordHash && !hasKeys && !hasSSHID {
			return nil, fmt.Errorf("user %q: at least one of password, password_hash, authorized_keys, or sshid is required", u.Username)
		}
		if hasPasswordHash && !isValidBcryptHash(u.PasswordHash) {
			return nil, fmt.Errorf("user %q: password_hash does not look like a valid bcrypt hash (length=%d)", u.Username, len(u.PasswordHash))
		}
		if _, err := netpolicy.Parse(u.AllowNetworks); err != nil {
			return nil, fmt.Errorf("user %q: allow_networks: %w", u.Username, err)
		}
	}
	for i := range cfg.Backends {
		if cfg.Backends[i].Region == "" {
			cfg.Backends[i].Region = defaultRegion
		}
		if cfg.Backends[i].PartSize == 0 {
			cfg.Backends[i].PartSize = defaultPartSize
		}
	}
	if _, err := netpolicy.Parse(cfg.Server.AllowNetworks); err != nil {
		return nil, fmt.Errorf("server: allow_networks: %w", err)
	}
	if err := cfg.resolvePaths(path); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// resolvePath returns p unchanged when absolute or empty, otherwise joined onto
// base. Used to make filesystem paths in the config independent of the process
// working directory.
func resolvePath(base, p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(base, p)
}

// resolvePaths anchors every filesystem path in the config to a base directory,
// defaulting to the config file's own directory (or server.base_dir when set).
// This makes host keys, cache/state files, and authorized_keys files resolve
// identically whether the process is started by systemd/OpenRC (fixed CWD) or
// run manually from any directory (e.g. `sftp2s3 -validate-config`). S3 prefixes
// and other non-filesystem fields are left untouched.
func (c *Config) resolvePaths(configPath string) error {
	base := c.Server.BaseDir
	if base == "" {
		abs, err := filepath.Abs(configPath)
		if err != nil {
			return fmt.Errorf("resolve config path: %w", err)
		}
		base = filepath.Dir(abs)
	} else if !filepath.IsAbs(base) {
		abs, err := filepath.Abs(configPath)
		if err != nil {
			return fmt.Errorf("resolve config path: %w", err)
		}
		base = filepath.Join(filepath.Dir(abs), base)
	}
	c.Server.BaseDir = base

	c.Server.HostKey = resolvePath(base, c.Server.HostKey)
	for i := range c.Server.HostKeys {
		c.Server.HostKeys[i] = resolvePath(base, c.Server.HostKeys[i])
	}
	c.Server.CacheDir = resolvePath(base, c.Server.CacheDir)
	c.Server.MetricsCertFile = resolvePath(base, c.Server.MetricsCertFile)
	c.Server.MetricsKeyFile = resolvePath(base, c.Server.MetricsKeyFile)
	c.Server.AuthFailures.StateFile = resolvePath(base, c.Server.AuthFailures.StateFile)

	for i := range c.Users {
		for j := range c.Users[i].AuthorizedKeys {
			if !looksLikePublicKey(c.Users[i].AuthorizedKeys[j]) {
				c.Users[i].AuthorizedKeys[j] = resolvePath(base, c.Users[i].AuthorizedKeys[j])
			}
		}
		if c.Users[i].SSHID != nil {
			c.Users[i].SSHID.CacheDir = resolvePath(base, c.Users[i].SSHID.CacheDir)
		}
	}
	return nil
}

// looksLikePublicKey reports whether an authorized_keys entry is an inline key
// rather than a file path. Mirrors the literal-key detection in the auth layer.
func looksLikePublicKey(s string) bool {
	s = strings.TrimSpace(s)
	for _, p := range []string{"ssh-", "ecdsa-sha2-", "sk-"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// envSubstitute replaces ${VAR} with environment values. Bare $VAR is left
// untouched so that values like bcrypt password hashes are not mangled.
// ${VAR:-default} uses a default if the variable is empty/unset.
// ${VAR:?message} returns an error if the variable is empty/unset.
func envSubstitute(data []byte) ([]byte, error) {
	var out bytes.Buffer
	for i := 0; i < len(data); {
		if data[i] != '$' {
			out.WriteByte(data[i])
			i++
			continue
		}
		if i+1 >= len(data) {
			out.WriteByte('$')
			break
		}

		if data[i+1] == '{' {
			end := bytes.IndexByte(data[i+2:], '}')
			if end < 0 {
				out.WriteByte('$')
				i++
				continue
			}
			end += i + 2
			name, mod, arg := parseEnvExpr(string(data[i+2 : end]))
			val, err := resolveEnv(name, mod, arg)
			if err != nil {
				return nil, err
			}
			out.WriteString(val)
			i = end + 1
			continue
		}

		// Leave bare $ (e.g. in bcrypt hashes) unchanged.
		out.WriteByte('$')
		i++
	}
	return out.Bytes(), nil
}

func parseEnvExpr(inner string) (name, mod, arg string) {
	parts := strings.SplitN(inner, ":", 2)
	name = parts[0]
	if len(parts) == 1 {
		return name, "", ""
	}
	rest := parts[1]
	if strings.HasPrefix(rest, "-") {
		return name, "-", rest[1:]
	}
	if strings.HasPrefix(rest, "?") {
		return name, "?", rest[1:]
	}
	return name, "", ""
}

func resolveEnv(name, mod, arg string) (string, error) {
	val := os.Getenv(name)
	if val == "" {
		switch mod {
		case "-":
			return arg, nil
		case "?":
			if arg == "" {
				arg = fmt.Sprintf("environment variable %q is required", name)
			}
			return "", fmt.Errorf("%s", arg)
		}
	}
	return val, nil
}

// isValidBcryptHash reports whether s is a well-formed bcrypt hash. bcrypt
// hashes are 60 characters long, start with $2a$, $2b$, or $2y$, and parse
// successfully with bcrypt.Cost.
func isValidBcryptHash(s string) bool {
	if len(s) != 60 {
		return false
	}
	if !strings.HasPrefix(s, "$2") {
		return false
	}
	if s[3] != '$' {
		return false
	}
	switch s[2] {
	case 'a', 'b', 'y':
		_, err := bcrypt.Cost([]byte(s))
		return err == nil
	}
	return false
}
