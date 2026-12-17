// Package notify sends operational events (backend health changes, an IP
// crossing the auth-failure threshold) to a configured webhook URL. Delivery is
// best-effort and asynchronous: it never blocks the caller and errors are only
// logged.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Event types emitted by sftp2s3.
const (
	EventBackendUnhealthy = "backend_unhealthy"
	EventBackendHealthy   = "backend_healthy"
	EventIPBlocked        = "ip_blocked"
)

// Event is the JSON payload POSTed to the webhook.
type Event struct {
	Event   string    `json:"event"`
	Message string    `json:"message"`
	Backend string    `json:"backend,omitempty"`
	Remote  string    `json:"remote,omitempty"`
	At      time.Time `json:"at"`
}

// Notifier POSTs events to a webhook. A zero-value or disabled Notifier is a
// no-op, so callers never need nil checks beyond calling Notify.
type Notifier struct {
	url    string
	token  string
	client *http.Client

	wg sync.WaitGroup
}

// New returns a Notifier for the given URL. An empty url yields a disabled
// (no-op) Notifier.
func New(url, token string) *Notifier {
	n := &Notifier{url: url, token: token}
	if url != "" {
		n.client = &http.Client{Timeout: 10 * time.Second}
	}
	return n
}

// Enabled reports whether a webhook is configured.
func (n *Notifier) Enabled() bool { return n != nil && n.url != "" }

// Notify queues an event for asynchronous delivery. It returns immediately.
func (n *Notifier) Notify(ev Event) {
	if !n.Enabled() {
		return
	}
	if ev.At.IsZero() {
		ev.At = time.Now().UTC()
	}
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		n.send(ev)
	}()
}

func (n *Notifier) send(ev Event) {
	body, err := json.Marshal(ev)
	if err != nil {
		slog.Warn("notify: marshal failed", "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.url, bytes.NewReader(body))
	if err != nil {
		slog.Warn("notify: request failed", "error", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "sftp2s3-notify")
	if n.token != "" {
		req.Header.Set("Authorization", "Bearer "+n.token)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		slog.Warn("notify: delivery failed", "event", ev.Event, "error", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		slog.Warn("notify: webhook returned error status", "event", ev.Event, "status", resp.StatusCode)
	}
}

// Wait blocks until all queued notifications have been delivered. Intended for
// tests and graceful shutdown.
func (n *Notifier) Wait() {
	if n == nil {
		return
	}
	n.wg.Wait()
}
