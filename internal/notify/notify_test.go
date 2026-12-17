package notify

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestNotifyDisabled(t *testing.T) {
	var hits int32
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
	}))
	defer srv.Close()

	n := New("", "")
	if n.Enabled() {
		t.Fatal("empty url should be disabled")
	}
	n.Notify(Event{Event: EventIPBlocked}) // no-op, must not panic
	n.Wait()
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatal("disabled notifier made a request")
	}
}

func TestNotifyDelivers(t *testing.T) {
	got := make(chan Event, 1)
	auth := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth <- r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		var ev Event
		_ = json.Unmarshal(b, &ev)
		got <- ev
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	n := New(srv.URL, "sekret")
	if !n.Enabled() {
		t.Fatal("should be enabled")
	}
	n.Notify(Event{Event: EventBackendUnhealthy, Message: "backup down", Backend: "backup"})
	n.Wait()

	ev := <-got
	if ev.Event != EventBackendUnhealthy || ev.Backend != "backup" {
		t.Fatalf("bad event: %+v", ev)
	}
	if ev.At.IsZero() {
		t.Fatal("expected At timestamp set")
	}
	if a := <-auth; a != "Bearer sekret" {
		t.Fatalf("auth header=%q", a)
	}
}

func TestNotifyErrorStatusIsNonFatal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	n := New(srv.URL, "")
	n.Notify(Event{Event: EventIPBlocked})
	n.Wait() // must return without panicking
}

func TestNilNotifierSafe(t *testing.T) {
	var n *Notifier
	if n.Enabled() {
		t.Fatal("nil should not be enabled")
	}
	n.Notify(Event{}) // no-op
	n.Wait()          // no-op
}
