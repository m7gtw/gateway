package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The log_delivery queue is the first workload on the durable queues.
// A log-destination batch is retried twice in memory (log_destinations.go)
// and, before this change, then dropped and counted. With durable_queues on, a
// batch that failed for a reason that may heal (timeout, unreachable, 5xx,
// 408/429, a replaced sink) is enqueued instead, keyed by its destination
// and content, and delivered again by any replica with backoff; a batch the
// destination denies or rejects, or one for a destination that no longer
// exists, becomes a dead letter at once. Records are request metadata, never
// prompt or answer. Delivery is at least once: a send that reached the
// destination but whose answer was lost is sent again, so consumers should
// deduplicate by request_id.
const logDeliveryQueue = "log_delivery"

func (s *Server) logDeliveryQueue() durableQueue {
	return durableQueue{
		name:        logDeliveryQueue,
		description: "Log-destination batches that exhausted their in-memory retries",
		profile:     func(d config.DurableQueuesConfig) config.QueueProfile { return d.LogDelivery },
		// With log_destinations off the jobs wait instead of failing.
		ready:  func(c *config.Config) bool { return c.Features["log_destinations"] },
		handle: s.redeliverLogBatch,
	}
}

// spillLogBatch enqueues a failed batch; false leaves the caller's drop.
func (s *Server) spillLogBatch(destination string, batch [][]byte) bool {
	if !s.config.Load().Features["durable_queues"] || s.store == nil || len(batch) == 0 {
		return false
	}
	payload := jsonl(batch)
	sum := sha256.Sum256(append([]byte(destination+"\x00"), payload...))
	// Bounded: the sink worker waits on this write, and records offered
	// meanwhile queue in memory (dropped when that queue is full).
	ctx, cancel := s.backgroundStoreContext(context.Background(), 2*time.Second)
	defer cancel()
	job, duplicate, err := s.enqueueDurable(ctx, logDeliveryQueue, destination, "log:"+hex.EncodeToString(sum[:]), payload)
	if err == nil && duplicate && job.State == "done" {
		// The same batch was delivered before and nothing would deliver it
		// again: count it as dropped rather than as queued.
		return false
	}
	if err != nil {
		class := "storage_unavailable"
		switch {
		case errors.Is(err, store.ErrQueueFull):
			class = "queue_full"
		case errors.Is(err, store.ErrQueuePayloadTooLarge):
			class = "payload_too_large"
		case errors.Is(err, errQueuesDisabled):
			return false
		}
		s.log.Warn("log_batch_queue_refused", "destination", destination, "records", len(batch), "error_class", class)
		return false
	}
	return true
}

// redeliverLogBatch sends a queued batch once through the destination's
// current sink; the queue owns the retries.
func (s *Server) redeliverLogBatch(ctx context.Context, job store.QueueJob) error {
	// Non-blocking under managed destinations: a replacement in progress is
	// retried later rather than waited for past the attempt's deadline.
	set := s.logs.selectSinks(s.config.Load(), true)
	if set == nil {
		return queueRetry("destination_unavailable")
	}
	sink := set.sinks[job.Subject]
	if sink == nil {
		return queuePermanent("destination_removed")
	}
	batch := [][]byte{}
	for _, line := range bytes.Split(job.Payload, []byte("\n")) {
		if len(line) > 0 {
			batch = append(batch, line)
		}
	}
	if len(batch) == 0 {
		return queuePermanent("invalid_payload")
	}
	object, err := sink.send(ctx, batch)
	if err != nil {
		class := logErrorClass(err)
		if errors.Is(err, errLogDenied) || errors.Is(err, errLogRejected) {
			return queuePermanent(class)
		}
		return queueRetry(class)
	}
	sink.sent.Add(int64(len(batch)))
	sink.batches.Add(1)
	sink.redelivered.Add(int64(len(batch)))
	sink.mu.Lock()
	sink.lastFlush, sink.lastObject, sink.lastError = time.Now().UTC(), object, ""
	sink.mu.Unlock()
	return nil
}
