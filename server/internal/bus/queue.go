package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"GOSpeak/internal/sfu"

	"github.com/nats-io/nats.go"
)

// jetStreamMaxWait 统一给 JetStream 请求（含 KV / queue 的同步等待）设上界，
// 避免网络分区时默认 5s 超时叠加调用方外层超时造成 goroutine 堆积。
const jetStreamMaxWait = 2 * time.Second

// JobEnvelope is a durable async job published to JetStream.
type JobEnvelope struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
	TS      int64           `json:"ts"`
}

// JobHandler processes one job; return error to Nak for retry.
type JobHandler func(job JobEnvelope) error

// JobQueueConfig opens a work-queue stream for async jobs.
type JobQueueConfig struct {
	URL    string
	Prefix string
	NC     *nats.Conn
	Name   string // consumer/durable name prefix
}

// JobQueue publishes and consumes jobs on {prefix}.jobs.>
type JobQueue struct {
	nc     *nats.Conn
	js     nats.JetStreamContext
	prefix string
	own    bool
	mu     sync.Mutex
	subs   []*nats.Subscription
}

// OpenJobQueue ensures stream {prefix}_jobs and returns a queue handle.
func OpenJobQueue(cfg JobQueueConfig) (*JobQueue, error) {
	if cfg.Prefix == "" {
		cfg.Prefix = "gospeak"
	}
	var nc *nats.Conn
	var err error
	own := false
	if cfg.NC != nil {
		nc = cfg.NC
	} else {
		if strings.TrimSpace(cfg.URL) == "" {
			return nil, fmt.Errorf("job queue: empty URL and nil NC")
		}
		nc, err = nats.Connect(cfg.URL, nats.Name(cfg.Prefix+"-jobs"), nats.Timeout(2*time.Second))
		if err != nil {
			return nil, fmt.Errorf("job queue connect: %w", err)
		}
		own = true
	}
	js, err := nc.JetStream(nats.MaxWait(jetStreamMaxWait))
	if err != nil {
		if own {
			nc.Close()
		}
		return nil, fmt.Errorf("job queue jetstream: %w", err)
	}
	stream := cfg.Prefix + "_jobs"
	subject := cfg.Prefix + ".jobs.>"
	if _, err := js.StreamInfo(stream); err != nil {
		_, err = js.AddStream(&nats.StreamConfig{
			Name:      stream,
			Subjects:  []string{subject},
			Retention: nats.LimitsPolicy,
			Storage:   nats.FileStorage,
			MaxAge:    24 * time.Hour,
		})
		if err != nil {
			if own {
				nc.Close()
			}
			return nil, fmt.Errorf("job queue stream: %w", err)
		}
	}
	return &JobQueue{nc: nc, js: js, prefix: cfg.Prefix, own: own}, nil
}

func (q *JobQueue) subjectFor(jobType string) string {
	return q.prefix + ".jobs." + jobType
}

// Publish enqueues a job. Subject = {prefix}.jobs.{type}
func (q *JobQueue) Publish(ctx context.Context, job JobEnvelope) error {
	_ = ctx
	if job.TS == 0 {
		job.TS = time.Now().UnixMilli()
	}
	if job.Type == "" {
		return fmt.Errorf("job queue: empty type")
	}
	b, err := json.Marshal(job)
	if err != nil {
		return err
	}
	opts := []nats.PubOpt{}
	if job.ID != "" {
		// 以 job ID 作为 JetStream MsgId，生产端重试/重放时由服务端去重。
		opts = append(opts, nats.MsgId(job.ID))
	}
	opts = append(opts, nats.Context(ctx))
	_, err = q.js.Publish(q.subjectFor(job.Type), b, opts...)
	return err
}

// PublishLiveKit enqueues a raw LiveKit webhook body.
func (q *JobQueue) PublishLiveKit(ctx context.Context, raw []byte) error {
	return q.Publish(ctx, JobEnvelope{
		ID:      fmt.Sprintf("lk-%d", time.Now().UnixNano()),
		Type:    sfu.DefaultProviderName,
		Payload: raw,
	})
}

// PublishSFUCleanup enqueues participant cleanup work.
func (q *JobQueue) PublishSFUCleanup(ctx context.Context, room, identity string, deleteRoom bool) error {
	payload, err := json.Marshal(map[string]interface{}{
		"room":        room,
		"identity":    identity,
		"delete_room": deleteRoom,
	})
	if err != nil {
		return fmt.Errorf("marshal sfu cleanup job: %w", err)
	}
	return q.Publish(ctx, JobEnvelope{
		ID:      fmt.Sprintf("cleanup-%s-%s-%d", room, identity, time.Now().UnixNano()),
		Type:    "sfu_cleanup",
		Payload: payload,
	})
}

// Consume starts a durable push consumer for all jobs (queue group = workers).
// handler errors Nak; success Ack.
func sanitizeDurable(s string) string {
	// JetStream durable names: A-Z a-z 0-9 - _ / = only; no '.' from hostnames.
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '/', r == '=':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "worker"
	}
	return out
}

func (q *JobQueue) Consume(durable string, handler JobHandler) (*nats.Subscription, error) {
	// All instances share one durable + queue group; NATS load-balances deliveries.
	_ = durable
	durableName := sanitizeDurable(q.prefix + "-worker")
	queueGroup := sanitizeDurable(q.prefix + "-workers")
	return q.consumeFiltered(q.prefix+".jobs.>", queueGroup, durableName, handler)
}

func (q *JobQueue) consumeFiltered(subject, queueGroup, durable string, handler JobHandler) (*nats.Subscription, error) {
	durableName := sanitizeDurable(durable)
	group := sanitizeDurable(queueGroup)
	sub, err := q.js.QueueSubscribe(
		subject,
		group,
		func(msg *nats.Msg) {
			var job JobEnvelope
			if err := json.Unmarshal(msg.Data, &job); err != nil {
				log.Printf("[JobQueue] bad job: %v", err)
				_ = msg.Term()
				return
			}
			if err := handler(job); err != nil {
				log.Printf("[JobQueue] handler type=%s err=%v", job.Type, err)
				_ = msg.Nak()
				return
			}
			_ = msg.Ack()
		},
		nats.Durable(durableName),
		nats.ManualAck(),
		nats.AckWait(30*time.Second),
		nats.MaxDeliver(5),
	)
	if err != nil {
		return nil, err
	}
	q.mu.Lock()
	q.subs = append(q.subs, sub)
	q.mu.Unlock()
	return sub, nil
}

// Close unsubscribes consumers and optionally closes owned connection.
func (q *JobQueue) Close() error {
	q.mu.Lock()
	for _, s := range q.subs {
		_ = s.Unsubscribe()
	}
	q.subs = nil
	q.mu.Unlock()
	if q.own && q.nc != nil {
		q.nc.Close()
	}
	return nil
}
