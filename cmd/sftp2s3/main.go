// Package main implements sftp2s3, an SFTP server that proxies uploads,
// downloads, listings, and deletions to one or more S3-compatible backends.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/matthewgall/sftp2s3/internal/auth"
	"github.com/matthewgall/sftp2s3/internal/config"
	"github.com/matthewgall/sftp2s3/internal/health"
	"github.com/matthewgall/sftp2s3/internal/metrics"
	"github.com/matthewgall/sftp2s3/internal/ratelimit"
	"github.com/matthewgall/sftp2s3/internal/server"
	"github.com/matthewgall/sftp2s3/internal/update"
)

var (
	Version   = "dev"
	Commit    = "unknown"
	BuildDate = "unknown"
)

// requireRecklessEnv returns an error if the named acknowledgement env var is
// not set. It is used to make enabling --insecure-log-passwords a deliberate
// two-step action.
// runSelfUpdate implements the -self-update subcommand. It refuses to run inside
// a container (where the image, not the binary, is the unit of upgrade), then
// atomically replaces the current executable after verifying its checksum.
func runSelfUpdate() int {
	if runningInContainer() {
		fmt.Fprintln(os.Stderr, "self-update is not supported inside a container; update the image instead")
		return 1
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "self-update: cannot locate executable: %v\n", err)
		return 1
	}
	// Resolve symlinks so we replace the real file, not a link. If resolution
	// fails we fall back to the reported path.
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = resolved
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	fmt.Printf("checking for updates (current: %s)...\n", Version)
	res, err := update.SelfUpdate(ctx, nil, Version, exe, false)
	if errors.Is(err, update.ErrUpToDate) {
		fmt.Printf("already on the latest version (%s)\n", Version)
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "self-update failed: %v\n", err)
		return 1
	}
	fmt.Printf("updated %s -> %s (%s)\n", res.FromVersion, res.ToVersion, res.AssetName)
	fmt.Printf("previous binary saved as %s\n", res.OldPath)
	fmt.Println("restart the service to run the new version")
	return 0
}

// startUpdateCheck performs a best-effort, non-destructive check for a newer
// release and logs it. It runs in the background and does nothing if disabled
// via SFTP2S3_DISABLE_UPDATE_CHECK or when the running version is non-semver
// (e.g. dev builds). The returned goroutine always terminates on ctx done.
func startUpdateCheck(ctx context.Context, current string) {
	if os.Getenv("SFTP2S3_DISABLE_UPDATE_CHECK") != "" {
		return
	}
	if runningInContainer() {
		return
	}
	go func() {
		checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		rel, err := update.Latest(checkCtx, nil, update.Owner, update.Repo)
		if err != nil {
			slog.Debug("update check failed", "error", err)
			return
		}
		if update.HasUpdate(current, rel.TagName) {
			slog.Info("a newer version is available",
				"current", current, "latest", rel.TagName, "hint", "run: sftp2s3 -self-update")
		}
	}()
}

// runningInContainer reports whether the process appears to run in a container,
// detected via /.dockerenv or a containerised cgroup. Self-update is disabled
// there because container images are replaced wholesale, not patched in place.
func runningInContainer() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	b, err := os.ReadFile("/proc/1/cgroup")
	if err == nil && (strings.Contains(string(b), "docker") || strings.Contains(string(b), "kubepods") || strings.Contains(string(b), "containerd")) {
		return true
	}
	return false
}

// runValidateConfig performs a full pre-flight check: load + env-substitute the
// config, then build the server state (which loads/generates host keys,
// resolves sshid.io keys, and probes every backend). It never binds a socket or
// serves, so it is safe to run before a SIGHUP reload or in a deploy pipeline.
func runValidateConfig(configPath string) int {
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config invalid: %v\n", err)
		return 1
	}
	if _, err := server.BuildState(cfg, metrics.NewMetrics(nil)); err != nil {
		fmt.Fprintf(os.Stderr, "config invalid: %v\n", err)
		return 1
	}

	fmt.Printf("config OK: %s\n", configPath)
	fmt.Printf("  users:    %d\n", len(cfg.Users))
	fmt.Printf("  backends: %d (all reachable)\n", len(cfg.Backends))
	for _, u := range cfg.Users {
		if u.Password != "" {
			fmt.Printf("  WARNING: user %q uses a plaintext password; switch to password_hash\n", u.Username)
		}
	}
	return 0
}

func requireRecklessEnv(name string) error {
	if os.Getenv(name) == "" {
		return fmt.Errorf("set %s to acknowledge you are intentionally leaking passwords", name)
	}
	return nil
}

// initLogger creates a structured logger using the requested level and format.
func initLogger(level, format string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "info":
		lvl = slog.LevelInfo
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{Level: lvl}
	var handler slog.Handler
	switch strings.ToLower(format) {
	case "json":
		handler = slog.NewJSONHandler(os.Stderr, opts)
	default:
		handler = slog.NewTextHandler(os.Stderr, opts)
	}
	return slog.New(handler)
}

func main() {
	os.Exit(run(os.Args, os.Stdin))
}

// run parses flags and executes the requested sub-command. It returns an exit
// code so that tests can exercise main() without calling os.Exit directly.
func run(args []string, stdin io.Reader) int {
	var configPath string
	var showVersion bool
	var hashPassword bool
	var hashPasswordOutput string
	var verifyPassword string
	var insecureLogPasswords bool
	var selfUpdate bool
	var validateConfig bool

	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&configPath, "c", "config.yaml", "path to config file")
	flags.BoolVar(&showVersion, "version", false, "print version and exit")
	flags.BoolVar(&hashPassword, "hash-password", false, "read a password from stdin and write a bcrypt hash to a file")
	flags.StringVar(&hashPasswordOutput, "hash-password-output", "", "output file for -hash-password (default sftp2s3.hash, use - for stdout)")
	flags.StringVar(&verifyPassword, "verify-password", "", "read a password from stdin and verify it against the provided bcrypt hash")
	flags.BoolVar(&selfUpdate, "self-update", false, "check GitHub Releases and atomically update this binary, then exit")
	flags.BoolVar(&validateConfig, "validate-config", false, "validate the config (host keys, backends, sshid) and exit without serving")
	flags.BoolVar(&insecureLogPasswords, "insecure-log-passwords", false, "INSECURE: log received plaintext passwords to stdout for debugging")
	if err := flags.Parse(args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "usage error: %v\n", err)
		return 1
	}

	if insecureLogPasswords {
		const recklessEnv = "SFTP2S3_I_AM_RECKLESSLY_LEAKING_PASSWORDS"
		if err := requireRecklessEnv(recklessEnv); err != nil {
			fmt.Fprintf(os.Stderr, "refusing to start with --insecure-log-passwords: %v\n", err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "WARNING: --insecure-log-passwords is enabled. Passwords will be printed in plaintext. Remove this flag immediately after debugging.\n")
		server.SetInsecureLogPasswords(true)
	}

	if showVersion {
		fmt.Printf("sftp2s3 %s (commit %s, built %s)\n", Version, Commit, BuildDate)
		return 0
	}

	if hashPassword {
		if hashPasswordOutput == "" {
			hashPasswordOutput = "sftp2s3.hash"
		}
		if err := runPasswordOp(stdin, hashPasswordOutput, auth.RunHashPassword); err != nil {
			fmt.Fprintf(os.Stderr, "hash password failed: %v\n", err)
			return 1
		}
		return 0
	}

	if verifyPassword != "" {
		if err := runPasswordOp(stdin, verifyPassword, auth.RunVerifyPassword); err != nil {
			fmt.Fprintf(os.Stderr, "verify password failed: %v\n", err)
			return 1
		}
		return 0
	}

	if selfUpdate {
		return runSelfUpdate()
	}

	if validateConfig {
		return runValidateConfig(configPath)
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config failed: %v\n", err)
		return 1
	}

	logger := initLogger(cfg.Server.LogLevel, cfg.Server.LogFormat)
	slog.SetDefault(logger)
	slog.Info("loaded config", "path", configPath, "users", len(cfg.Users), "backends", len(cfg.Backends))

	reg := metrics.NewRegistry()
	m := metrics.NewMetrics(reg)

	state, err := server.BuildState(cfg, m)
	if err != nil {
		slog.Error("build server state failed", "error", err)
		return 1
	}

	currentState := &atomic.Pointer[server.State]{}
	currentState.Store(state)

	connLimiter := ratelimit.NewUserConnLimiter(cfg.Users)
	rateRegistry := ratelimit.NewUserRateRegistry(cfg.Users)
	acceptLimiter := ratelimit.NewAcceptRateLimiter(cfg.Server.MaxConnectionsPerSecond)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	healthInterval := 30 * time.Second
	if cfg.Server.BackendHealthInterval != "" {
		d, err := time.ParseDuration(cfg.Server.BackendHealthInterval)
		if err != nil {
			slog.Error("invalid backend_health_interval", "value", cfg.Server.BackendHealthInterval, "error", err)
			return 1
		}
		healthInterval = d
	}
	monitor := health.NewHealthMonitor(state, m, healthInterval)
	monitor.SetNotifier(state.Notifier())

	if cfg.Server.MetricsAddr != "" {
		metricsListener, err := net.Listen("tcp", cfg.Server.MetricsAddr)
		if err != nil {
			slog.Error("metrics listen failed", "error", err)
			return 1
		}
		metrics.StartServer(ctx, metricsListener, reg, monitor, cfg.Server.MetricsToken, cfg.Server.MetricsCertFile, cfg.Server.MetricsKeyFile)
	}

	trackerCtx, trackerCancel := context.WithCancel(ctx)
	defer trackerCancel()
	state.Tracker().Start(trackerCtx)

	go monitor.Start(ctx)

	startUpdateCheck(ctx, Version)

	sighupCh := make(chan os.Signal, 1)
	signal.Notify(sighupCh, syscall.SIGHUP)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-sighupCh:
				slog.Info("received SIGHUP, reloading config")

				newCfg, err := config.Load(configPath)
				if err != nil {
					slog.Error("reload failed: load config", "error", err)
					continue
				}

				newLogger := initLogger(newCfg.Server.LogLevel, newCfg.Server.LogFormat)
				slog.SetDefault(newLogger)

				oldState := currentState.Load()
				if oldState != nil && (newCfg.Server.Host != oldState.Cfg().Server.Host || newCfg.Server.Port != oldState.Cfg().Server.Port) {
					slog.Warn("listener address changed; restart required for new address to take effect")
				}

				newState, err := server.BuildState(newCfg, m)
				if err != nil {
					slog.Error("reload failed: build state", "error", err)
					continue
				}

				trackerCancel()
				trackerCtx, trackerCancel = context.WithCancel(ctx)
				newState.Tracker().Start(trackerCtx)

				connLimiter.Update(newCfg.Users)
				rateRegistry.Update(newCfg.Users)
				currentState.Store(newState)
				slog.Info("config reloaded", "users", len(newCfg.Users), "backends", len(newCfg.Backends))
			}
		}
	}()

	shutdownTimeout := 30 * time.Second
	if cfg.Server.ShutdownTimeout != "" {
		d, err := time.ParseDuration(cfg.Server.ShutdownTimeout)
		if err != nil {
			slog.Error("invalid shutdown_timeout", "value", cfg.Server.ShutdownTimeout, "error", err)
			return 1
		}
		shutdownTimeout = d
	}

	addr := fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		slog.Error("listen failed", "error", err)
		return 1
	}
	if err := server.Run(ctx, listener, shutdownTimeout, currentState, connLimiter, rateRegistry, acceptLimiter); err != nil {
		slog.Error("run server failed", "error", err)
		return 1
	}
	// Let any in-flight webhook deliveries finish before exiting.
	state.Notifier().Wait()
	return 0
}

// passwordOp is the signature of auth.RunHashPassword and auth.RunVerifyPassword.
type passwordOp func(string) error

// runPasswordOp temporarily swaps os.Stdin so that the auth package reads from
// the supplied reader. It restores the original stdin before returning.
func runPasswordOp(stdin io.Reader, arg string, op passwordOp) error {
	if stdin != nil {
		oldStdin := os.Stdin
		f, ok := stdin.(*os.File)
		if ok {
			os.Stdin = f
			defer func() { os.Stdin = oldStdin }()
		}
	}
	return op(arg)
}
