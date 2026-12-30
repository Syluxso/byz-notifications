// Package consumer runs the byz-notifications Kafka consumer group
// ("notifications") with manual per-record commits and transactional
// deduplication via notifications.processed_events.
package consumer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Handler processes one Kafka record. Return nil when handled (including
// duplicates), Permanent(err) to skip a malformed record without crash-looping,
// or any other error to retry with backoff.
type Handler func(ctx context.Context, rec *kgo.Record) error

type permanentError struct{ err error }

func (p permanentError) Error() string { return p.err.Error() }
func (p permanentError) Unwrap() error { return p.err }

// Permanent marks err as unrecoverable so the consumer commits past it.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

// IsPermanent reports whether err was wrapped with Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}

// Options configures a Consumer.
type Options struct {
	Name       string
	Brokers    []string
	Group      string
	Topics     []string
	Enabled    bool
	Logger     *slog.Logger
	MinBackoff time.Duration
	MaxBackoff time.Duration
	ExtraOpts  []kgo.Opt
}

// Consumer owns one Kafka consumer group member.
type Consumer struct {
	opts   Options
	h      Handler
	client *kgo.Client

	mu      sync.Mutex
	closed  bool
	running bool
	done    chan struct{}
}

var (
	metricsOnce sync.Once
	recordsCnt  *prometheus.CounterVec
	errorsCnt   *prometheus.CounterVec
	lagGauge    *prometheus.GaugeVec
	retryGauge  *prometheus.GaugeVec
)

func initMetrics() {
	metricsOnce.Do(func() {
		recordsCnt = prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notifications_consumer_records_total",
			Help: "Kafka records processed by byz-notifications, by result (ok, skipped).",
		}, []string{"consumer", "result"})
		errorsCnt = prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notifications_consumer_errors_total",
			Help: "Kafka consumer errors by kind (fetch, handle, commit).",
		}, []string{"consumer", "kind"})
		lagGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "notifications_consumer_lag",
			Help: "Records behind partition high watermark after the last poll.",
		}, []string{"consumer", "topic", "partition"})
		retryGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "notifications_consumer_record_attempts",
			Help: "Failed attempts so far on the record a partition is stuck on; 0 once it is handled. A value that keeps rising means a poison record (see README).",
		}, []string{"consumer", "topic", "partition"})
		prometheus.MustRegister(recordsCnt, errorsCnt, lagGauge, retryGauge)
	})
}

// New constructs a Consumer. When Enabled is false or Brokers is empty, Run is a no-op.
func New(opts Options, h Handler) (*Consumer, error) {
	initMetrics()
	if opts.Name == "" {
		opts.Name = opts.Group
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.MinBackoff <= 0 {
		opts.MinBackoff = 250 * time.Millisecond
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = 30 * time.Second
	}
	c := &Consumer{opts: opts, h: h}
	if !opts.Enabled || len(opts.Brokers) == 0 {
		return c, nil
	}
	if h == nil || opts.Group == "" || len(opts.Topics) == 0 {
		return nil, errors.New("consumer: handler, group, and topics are required")
	}
	kopts := []kgo.Opt{
		kgo.SeedBrokers(opts.Brokers...),
		kgo.ClientID("byz-notifications." + opts.Name),
		kgo.ConsumerGroup(opts.Group),
		kgo.ConsumeTopics(opts.Topics...),
		kgo.DisableAutoCommit(),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	}
	kopts = append(kopts, opts.ExtraOpts...)
	cl, err := kgo.NewClient(kopts...)
	if err != nil {
		return nil, fmt.Errorf("consumer: kafka client: %w", err)
	}
	c.client = cl
	return c, nil
}

// Run polls and processes records until ctx is canceled or Close is called.
func (c *Consumer) Run(ctx context.Context) {
	if c.client == nil {
		return
	}
	c.mu.Lock()
	if c.closed || c.running {
		c.mu.Unlock()
		return
	}
	done := make(chan struct{})
	c.running = true
	c.done = done
	c.mu.Unlock()
	defer close(done)

	for {
		fetches := c.client.PollFetches(ctx)
		if fetches.IsClientClosed() || ctx.Err() != nil {
			return
		}
		for _, fe := range fetches.Errors() {
			if errors.Is(fe.Err, context.Canceled) || errors.Is(fe.Err, kgo.ErrClientClosed) {
				return
			}
			errorsCnt.WithLabelValues(c.opts.Name, "fetch").Inc()
			c.opts.Logger.Warn("kafka fetch error", "consumer", c.opts.Name, "topic", fe.Topic, "partition", fe.Partition, "err", fe.Err)
		}
		fetches.EachPartition(func(p kgo.FetchTopicPartition) {
			if len(p.Records) == 0 {
				return
			}
			last := p.Records[len(p.Records)-1].Offset
			if lag := p.HighWatermark - last - 1; lag >= 0 {
				lagGauge.WithLabelValues(c.opts.Name, p.Topic, strconv.Itoa(int(p.Partition))).Set(float64(lag))
			}
			for _, rec := range p.Records {
				if !c.handleOne(ctx, rec) {
					return
				}
			}
		})
	}
}

// handleOne retries a record until it succeeds or is Permanent. A record that
// fails for a reason the handler does not mark Permanent blocks its partition;
// notifications_consumer_record_attempts and the attempt count in the log show
// it. README "Stuck Kafka record" covers moving past one.
func (c *Consumer) handleOne(ctx context.Context, rec *kgo.Record) bool {
	backoff := c.opts.MinBackoff
	attempts := c.retryGaugeFor(rec)
	defer attempts.Set(0)
	for attempt := 1; ; attempt++ {
		err := c.callSafe(ctx, rec)
		if err == nil {
			recordsCnt.WithLabelValues(c.opts.Name, "ok").Inc()
			break
		}
		if ctx.Err() != nil {
			return false
		}
		if IsPermanent(err) {
			recordsCnt.WithLabelValues(c.opts.Name, "skipped").Inc()
			c.opts.Logger.Warn("kafka record skipped", "consumer", c.opts.Name, "topic", rec.Topic, "partition", rec.Partition, "offset", rec.Offset, "err", err)
			break
		}
		errorsCnt.WithLabelValues(c.opts.Name, "handle").Inc()
		attempts.Set(float64(attempt))
		c.opts.Logger.Warn("kafka handle failed; retrying", "consumer", c.opts.Name, "topic", rec.Topic,
			"partition", rec.Partition, "offset", rec.Offset, "attempt", attempt, "backoff", backoff, "err", err)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > c.opts.MaxBackoff {
			backoff = c.opts.MaxBackoff
		}
	}

	commitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.client.CommitRecords(commitCtx, rec); err != nil && !errors.Is(err, kgo.ErrClientClosed) {
		errorsCnt.WithLabelValues(c.opts.Name, "commit").Inc()
		c.opts.Logger.Warn("kafka commit failed", "consumer", c.opts.Name, "topic", rec.Topic, "offset", rec.Offset, "err", err)
	}
	return true
}

func (c *Consumer) retryGaugeFor(rec *kgo.Record) prometheus.Gauge {
	return retryGauge.WithLabelValues(c.opts.Name, rec.Topic, strconv.Itoa(int(rec.Partition)))
}

func (c *Consumer) callSafe(ctx context.Context, rec *kgo.Record) (err error) {
	defer func() {
		if r := recover(); r != nil {
			c.opts.Logger.Error("kafka handler panicked", "consumer", c.opts.Name, "topic", rec.Topic, "offset", rec.Offset, "panic", r, "stack", string(debug.Stack()))
			err = Permanent(fmt.Errorf("panic: %v", r))
		}
	}()
	return c.h(ctx, rec)
}

// Close shuts down the underlying Kafka client and waits for Run to exit
// without racing against Run startup.
func (c *Consumer) Close(_ context.Context) error {
	c.mu.Lock()
	alreadyClosed := c.closed
	c.closed = true
	done := c.done
	client := c.client
	c.mu.Unlock()

	if !alreadyClosed && client != nil {
		client.Close()
	}
	if done != nil {
		<-done
	}
	return nil
}
