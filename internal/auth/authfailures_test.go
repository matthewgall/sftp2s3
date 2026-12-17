package auth

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/matthewgall/sftp2s3/internal/config"
)

func TestAuthFailureTrackerBlock(t *testing.T) {
	tracker, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:   3,
		Window:        "1m",
		BlockDuration: "1m",
	})
	if err != nil {
		t.Fatal(err)
	}

	remote := "1.2.3.4"
	if tracker.IsBlocked(remote) {
		t.Fatal("should not be blocked initially")
	}

	tracker.Record(remote)
	tracker.Record(remote)
	if tracker.IsBlocked(remote) {
		t.Fatal("should not be blocked before threshold")
	}

	tracker.Record(remote)
	if !tracker.IsBlocked(remote) {
		t.Fatal("should be blocked after threshold")
	}
}

func TestAuthFailureTrackerWindowExpiry(t *testing.T) {
	tracker, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:   2,
		Window:        "50ms",
		BlockDuration: "1m",
	})
	if err != nil {
		t.Fatal(err)
	}

	remote := "1.2.3.4"
	tracker.Record(remote)
	time.Sleep(60 * time.Millisecond)
	tracker.Record(remote)

	if tracker.IsBlocked(remote) {
		t.Fatal("old attempt should have expired")
	}
}

func TestAuthFailureTrackerSaveLoad(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.json")

	tracker, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:   2,
		Window:        "1m",
		BlockDuration: "1h",
		StateFile:     stateFile,
	})
	if err != nil {
		t.Fatal(err)
	}

	remote := "1.2.3.4"
	tracker.Record(remote)
	tracker.Record(remote)
	if !tracker.IsBlocked(remote) {
		t.Fatal("expected blocked before save")
	}

	if err := tracker.save(); err != nil {
		t.Fatal(err)
	}

	tracker2, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:   2,
		Window:        "1m",
		BlockDuration: "1h",
		StateFile:     stateFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !tracker2.IsBlocked(remote) {
		t.Fatal("expected blocked after load")
	}

	data, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatal("state file is empty")
	}
}

func TestAuthFailureTrackerStartSavesOnShutdown(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.json")

	tracker, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:   2,
		Window:        "1m",
		BlockDuration: "1h",
		StateFile:     stateFile,
		SaveInterval:  "1h", // long interval so shutdown triggers the save
	})
	if err != nil {
		t.Fatal(err)
	}

	remote := "1.2.3.4"
	tracker.Record(remote)
	tracker.Record(remote)

	ctx, cancel := context.WithCancel(context.Background())
	tracker.Start(ctx)
	cancel()
	time.Sleep(50 * time.Millisecond) // let goroutine finish

	tracker2, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:   2,
		Window:        "1m",
		BlockDuration: "1h",
		StateFile:     stateFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !tracker2.IsBlocked(remote) {
		t.Fatal("expected state to be saved on shutdown")
	}
}

func TestAuthFailureTrackerTarpit(t *testing.T) {
	tracker, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:   2,
		Window:        "1m",
		BlockDuration: "1h",
		TarpitDelay:   "100ms",
	})
	if err != nil {
		t.Fatal(err)
	}

	remote := "1.2.3.4"
	tracker.Record(remote)
	tracker.Record(remote)

	start := time.Now()
	tracker.Tarpit(remote)
	if time.Since(start) < 50*time.Millisecond {
		t.Fatal("expected tarpit delay")
	}
}

func TestAuthFailureTrackerLoadPrunesExpiredAttempts(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.json")
	old := time.Now().Add(-24 * time.Hour).Format(time.RFC3339Nano)
	data := `{"attempts":{"1.2.3.4":["` + old + `"]},"blocked":{}}`
	if err := os.WriteFile(stateFile, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}

	tracker, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:   2,
		Window:        "1m",
		BlockDuration: "1h",
		StateFile:     stateFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if tracker.IsBlocked("1.2.3.4") {
		t.Fatal("expected expired attempt to be pruned")
	}
}

func TestAuthFailureTrackerLoadInvalidJSON(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.json")
	if err := os.WriteFile(stateFile, []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}

	_, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:   2,
		Window:        "1m",
		BlockDuration: "1h",
		StateFile:     stateFile,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAuthFailureTrackerSavePrunesExpired(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.json")

	tracker, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:   2,
		Window:        "1m",
		BlockDuration: "1ms",
		StateFile:     stateFile,
	})
	if err != nil {
		t.Fatal(err)
	}

	remote := "1.2.3.4"
	tracker.Record(remote)
	tracker.Record(remote)
	if !tracker.IsBlocked(remote) {
		t.Fatal("expected blocked")
	}

	time.Sleep(5 * time.Millisecond)
	if err := tracker.save(); err != nil {
		t.Fatal(err)
	}

	tracker2, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:   2,
		Window:        "1m",
		BlockDuration: "1ms",
		StateFile:     stateFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if tracker2.IsBlocked(remote) {
		t.Fatal("expected expired block to be pruned on save")
	}
}

func TestAuthFailureTrackerStartNoOp(t *testing.T) {
	tracker, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:  2,
		Window:       "1m",
		StateFile:    t.TempDir(), // directory path, but interval is 0 so Start returns early
		SaveInterval: "0",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracker.Start(ctx) // should return immediately without starting a goroutine
}

func TestAuthFailureTrackerSaveError(t *testing.T) {
	dir := t.TempDir()
	tracker, err := NewFailureTracker(config.AuthFailuresConfig{
		MaxAttempts:   2,
		Window:        "1m",
		BlockDuration: "1h",
		StateFile:     dir, // directory path causes write failure
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tracker.save(); err == nil {
		t.Fatal("expected save error for directory path")
	}
}

type fakeBlockNotifier struct {
	mu    sync.Mutex
	count int
	last  string
}

func (f *fakeBlockNotifier) Notify(ev BlockEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count++
	f.last = ev.Remote
}

func TestTrackerNotifiesOnNewlyBlocked(t *testing.T) {
	tracker, err := NewFailureTracker(config.AuthFailuresConfig{MaxAttempts: 2, BlockDuration: "10m"})
	if err != nil {
		t.Fatal(err)
	}
	n := &fakeBlockNotifier{}
	tracker.SetNotifier(n)

	tracker.Record("1.2.3.4:22") // below threshold
	if n.count != 0 {
		t.Fatalf("no event expected below threshold, got %d", n.count)
	}
	tracker.Record("1.2.3.4:22") // crosses -> block
	if n.count != 1 {
		t.Fatalf("expected 1 event on block, got %d", n.count)
	}
	// Further failures while still blocked must not re-notify.
	tracker.Record("1.2.3.4:22")
	tracker.Record("1.2.3.4:22")
	if n.count != 1 {
		t.Fatalf("expected still 1 event while blocked, got %d", n.count)
	}
	if n.last != "1.2.3.4:22" {
		t.Fatalf("last=%q", n.last)
	}
}
