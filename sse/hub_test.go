package sse

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHubStreamPingAndNonBlockingPublish(t *testing.T) {
	hub := New(Options{Heartbeat: 30 * time.Millisecond, TTL: 2 * time.Second})
	defer hub.Close(context.Background())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.Subscribe(r.Context(), w, "user-1")
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect sse: %v", err)
	}
	defer resp.Body.Close()

	// Wait for registration.
	deadline := time.Now().Add(time.Second)
	for hub.ActiveCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if hub.ActiveCount() != 1 {
		t.Fatalf("expected 1 active subscriber, got %d", hub.ActiveCount())
	}

	hub.Publish("user-1", map[string]any{"type": "new_notification", "unreadCount": 2})

	br := bufio.NewReader(resp.Body)
	var sawEvent, sawData, sawPing bool
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for i := 0; i < 20 && !(sawEvent && sawData && sawPing); i++ {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			if line == "event: notification" {
				sawEvent = true
			}
			if strings.HasPrefix(line, "data: ") && strings.Contains(line, `"unreadCount":2`) {
				sawData = true
			}
			if line == ":ping" {
				sawPing = true
			}
		}
	}()

	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE frames")
	}
	if !sawEvent || !sawData || !sawPing {
		t.Fatalf("missing frames: event=%v data=%v ping=%v", sawEvent, sawData, sawPing)
	}

	// Slow/stuck subscriber with full buffer is pruned without blocking Publish.
	stuck := &subscriber{ch: make(chan []byte, 1)}
	stuck.ch <- []byte("full")
	hub.add("user-slow", stuck)
	hub.Publish("user-slow", map[string]string{"type": "overflow"})
	if hub.ActiveCount() != 1 {
		t.Fatalf("expected stuck subscriber pruned (active=1), got %d", hub.ActiveCount())
	}

	// Close terminates open subscriptions promptly; subsequent Subscribe returns immediately.
	_ = hub.Close(context.Background())
	if hub.ActiveCount() != 0 {
		t.Fatalf("expected 0 active subscribers after Close, got %d", hub.ActiveCount())
	}
	rr := httptest.NewRecorder()
	hub.Subscribe(context.Background(), rr, "user-after-close")
	if rr.Flushed {
		t.Fatal("Subscribe after Close should not flush response headers")
	}
}
