// Package sse manages per-user Server-Sent Events subscribers for in-app
// notification pushes with non-blocking post-commit fan-out.
package sse

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

const (
	defaultHeartbeat = 25 * time.Second
	defaultTTL       = 30 * time.Minute
	clientBufferSize = 16
)

// Options tunes Hub timers (mostly for fast tests).
type Options struct {
	Heartbeat time.Duration
	TTL       time.Duration
	Logger    *slog.Logger
}

type subscriber struct {
	ch chan []byte
}

// Hub fans out SSE notification events to active browser tabs.
type Hub struct {
	mu        sync.RWMutex
	subs      map[string]map[*subscriber]struct{}
	closed    bool
	heartbeat time.Duration
	ttl       time.Duration
	log       *slog.Logger
}

// StreamKey isolates SSE subscriptions and broadcasts per (organization_id, user_id).
func StreamKey(orgID, userID string) string {
	return orgID + ":" + userID
}

// New builds an SSE Hub with Java-matching defaults (25s :ping, 30m TTL).
func New(opts Options) *Hub {
	if opts.Heartbeat <= 0 {
		opts.Heartbeat = defaultHeartbeat
	}
	if opts.TTL <= 0 {
		opts.TTL = defaultTTL
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Hub{
		subs:      make(map[string]map[*subscriber]struct{}),
		heartbeat: opts.Heartbeat,
		ttl:       opts.TTL,
		log:       opts.Logger,
	}
}

// Subscribe streams SSE events to w until the client disconnects, TTL elapses,
// or Close is called. Slow clients are pruned instead of blocking publishers.
func (h *Hub) Subscribe(ctx context.Context, w http.ResponseWriter, userID string) {
	sub := &subscriber{ch: make(chan []byte, clientBufferSize)}
	if !h.add(userID, sub) {
		return
	}
	defer h.remove(userID, sub)

	rc := http.NewResponseController(w)
	const writeTimeout = 15 * time.Second

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
	if err := rc.Flush(); err != nil {
		return
	}
	_ = rc.SetWriteDeadline(time.Time{})

	writeFrame := func(frame []byte) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
		if _, err := w.Write(frame); err != nil {
			return false
		}
		if err := rc.Flush(); err != nil {
			return false
		}
		_ = rc.SetWriteDeadline(time.Time{})
		return true
	}

	ping := time.NewTicker(h.heartbeat)
	defer ping.Stop()
	ttl := time.NewTimer(h.ttl)
	defer ttl.Stop()

	h.log.Info("SSE subscribed", "user_id", userID)
	defer h.log.Info("SSE disconnected", "user_id", userID)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ttl.C:
			return
		case msg, ok := <-sub.ch:
			if !ok {
				return
			}
			if !writeFrame(msg) {
				return
			}
		case <-ping.C:
			if !writeFrame([]byte(":ping\n\n")) {
				return
			}
		}
	}
}

// Publish asynchronously delivers payload to every active stream for userID.
// A slow or stuck subscriber whose buffer is full is pruned immediately so
// callers (POST /in-app) are never stalled.
func (h *Hub) Publish(userID string, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		h.log.Warn("SSE marshal failed", "user_id", userID, "err", err)
		return
	}
	frame := make([]byte, 0, len(raw)+32)
	frame = append(frame, "event: notification\ndata: "...)
	frame = append(frame, raw...)
	frame = append(frame, "\n\n"...)

	var dead []*subscriber
	h.mu.RLock()
	for sub := range h.subs[userID] {
		select {
		case sub.ch <- frame:
		default:
			dead = append(dead, sub)
		}
	}
	h.mu.RUnlock()

	if len(dead) > 0 {
		h.mu.Lock()
		if set := h.subs[userID]; set != nil {
			for _, sub := range dead {
				if _, ok := set[sub]; ok {
					delete(set, sub)
					close(sub.ch)
				}
			}
			if len(set) == 0 {
				delete(h.subs, userID)
			}
		}
		h.mu.Unlock()
		h.log.Info("SSE slow/dead clients pruned", "user_id", userID, "count", len(dead))
	}
}

// ActiveCount returns the total number of open SSE streams.
func (h *Hub) ActiveCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	total := 0
	for _, set := range h.subs {
		total += len(set)
	}
	return total
}

// Close terminates all open SSE subscriptions during graceful shutdown.
func (h *Hub) Close(_ context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for userID, set := range h.subs {
		for sub := range set {
			close(sub.ch)
		}
		delete(h.subs, userID)
	}
	return nil
}

func (h *Hub) add(userID string, sub *subscriber) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	if h.subs[userID] == nil {
		h.subs[userID] = make(map[*subscriber]struct{})
	}
	h.subs[userID][sub] = struct{}{}
	return true
}

func (h *Hub) remove(userID string, sub *subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.subs[userID]
	if set == nil {
		return
	}
	if _, ok := set[sub]; ok {
		delete(set, sub)
		close(sub.ch)
	}
	if len(set) == 0 {
		delete(h.subs, userID)
	}
}
