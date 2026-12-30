package consumer

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
)

func TestConsumerRetrySkipPanicAndCloseBeforeCancel(t *testing.T) {
	cluster, err := kfake.NewCluster(
		kfake.NumBrokers(1),
		kfake.SeedTopics(1, "test.topic"),
	)
	if err != nil {
		t.Fatalf("kfake: %v", err)
	}
	defer cluster.Close()

	var attempts atomic.Int32
	done := make(chan struct{})
	c, err := New(Options{
		Name:       "unit",
		Brokers:    cluster.ListenAddrs(),
		Group:      "unit-group",
		Topics:     []string{"test.topic"},
		Enabled:    true,
		MinBackoff: 5 * time.Millisecond,
		MaxBackoff: 20 * time.Millisecond,
	}, func(_ context.Context, rec *kgo.Record) error {
		switch string(rec.Value) {
		case "retry-then-ok":
			if attempts.Add(1) < 2 {
				return errors.New("transient")
			}
			return nil
		case "permanent":
			return Permanent(errors.New("bad json"))
		case "panic":
			panic("boom")
		case "last":
			close(done)
			return nil
		}
		return nil
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Intentionally pass non-canceled context to prove Close() exits cleanly without deadlock.
	ctx := context.Background()
	go c.Run(ctx)

	prod, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...))
	if err != nil {
		t.Fatalf("producer: %v", err)
	}
	defer prod.Close()

	for _, msg := range []string{"retry-then-ok", "permanent", "panic", "last"} {
		if err := prod.ProduceSync(ctx, &kgo.Record{Topic: "test.topic", Value: []byte(msg)}).FirstErr(); err != nil {
			t.Fatalf("produce %s: %v", msg, err)
		}
	}

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for consumer to process all messages")
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts on retry-then-ok, got %d", attempts.Load())
	}

	closed := make(chan error, 1)
	go func() { closed <- c.Close(ctx) }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close deadlocked when called before ctx cancel")
	}
}

func TestSanitizeOptionalUUID(t *testing.T) {
	empty := "   "
	if got, err := sanitizeOptionalUUID(&empty, "tenantId"); err != nil || got != nil {
		t.Fatalf("empty: got=(%v,%v), want (nil,nil)", got, err)
	}
	bad := "not-a-uuid"
	if _, err := sanitizeOptionalUUID(&bad, "tenantId"); err == nil {
		t.Fatal("expected error for malformed UUID")
	}
	good := "00000000-0000-4000-8000-000000000001"
	got, err := sanitizeOptionalUUID(&good, "tenantId")
	if err != nil || got == nil || *got != good {
		t.Fatalf("valid: got=(%v,%v), want %q", got, err, good)
	}
}
