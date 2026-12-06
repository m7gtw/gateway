package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Two more workloads on the durable queues, each changed only while
// durable_queues is on.
//
// alert_delivery: the alert outbox retries a delivery itself (eight attempts,
// up to an hour apart) and then marks it failed. For a failure that may heal
// (timeout, unreachable, 5xx, 429), the failed delivery is now handed to this
// queue, retried with the queue's backoff, and kept as a dead letter an
// operator reprocesses from Durable queues. The payload names the delivery
// only (channel, alert, event); the alert is read again from its source and
// the channel's current configuration sends it.
//
// fx_refresh: without the queue every replica fetches the reference rates
// on its own timer. With it, each replica's timer enqueues one job per
// refresh slot under the same idempotency key, so one replica fetches per
// slot for the whole deployment, a failed fetch is retried with backoff and,
// past its attempts, kept as a dead letter; every replica still reloads the
// latest stored day on its timer.
const alertDeliveryQueue = "alert_delivery"
const fxRefreshQueue = "fx_refresh"

type alertDeliveryJob struct {
	ChannelID string `json:"channel_id"`
	AlertID   string `json:"alert_id"`
	Event     string `json:"event"`
}

func (s *Server) alertDeliveryQueue() durableQueue {
	return durableQueue{
		name:        alertDeliveryQueue,
		description: "Alert deliveries the outbox gave up on after its own attempts",
		profile:     func(d config.DurableQueuesConfig) config.QueueProfile { return d.AlertDelivery },
		ready:       func(c *config.Config) bool { return c.Features["alert_channels"] },
		handle:      s.redeliverAlert,
	}
}

// spillAlertDelivery queues a delivery the outbox marked failed. A refusal
// leaves it failed, as before, with a warning.
func (s *Server) spillAlertDelivery(d store.AlertDelivery) {
	if !s.config.Load().Features["durable_queues"] || s.store == nil {
		return
	}
	payload, _ := json.Marshal(alertDeliveryJob{ChannelID: d.ChannelID, AlertID: d.AlertID, Event: d.Event})
	ctx, cancel := s.backgroundStoreContext(context.Background(), 2*time.Second)
	defer cancel()
	// Keyed by the delivery, so a delivery is queued once; a manual retry
	// that fails again finds its existing job.
	if _, _, err := s.enqueueDurable(ctx, alertDeliveryQueue, d.ChannelID, "alert:"+d.ChannelID+":"+d.AlertID, payload); err != nil && !errors.Is(err, errQueuesDisabled) {
		class := "storage_unavailable"
		if errors.Is(err, store.ErrQueueFull) {
			class = "queue_full"
		}
		s.log.Warn("alert_delivery_queue_refused", "channel_id", d.ChannelID, "alert_id", d.AlertID, "error_class", class)
	}
}

// redeliverAlert sends a queued delivery once through the channel's current
// configuration; the queue owns the retries.
func (s *Server) redeliverAlert(ctx context.Context, job store.QueueJob) error {
	var p alertDeliveryJob
	if json.Unmarshal(job.Payload, &p) != nil || p.ChannelID == "" || p.AlertID == "" || p.Event == "" || p.ChannelID != job.Subject {
		return queuePermanent("invalid_payload")
	}
	c := s.config.Load()
	var channel *config.AlertChannel
	for i := range c.Alerting.Channels {
		if c.Alerting.Channels[i].ID == p.ChannelID && !c.Alerting.Channels[i].Disabled {
			channel = &c.Alerting.Channels[i]
		}
	}
	if channel == nil {
		return queuePermanent("destination_removed")
	}
	d := store.AlertDelivery{ChannelID: p.ChannelID, AlertID: p.AlertID, Event: p.Event}
	payload, ctx, bounded, err := s.alertSource(ctx, ctx, d)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return queueRetry("source_unavailable")
	}
	var result alertResult
	// The outbox row is held while sending, so a manual retry of the same
	// delivery cannot send it at the same time.
	found, err := s.store.RedeliverFailedAlert(ctx, p.ChannelID, p.AlertID, func() (bool, int) {
		started := time.Now()
		result = s.sendAlert(bounded, c, *channel, payload)
		s.traceAlertDelivery(bounded, payload, result, started)
		return result.Delivered, result.HTTPStatus
	})
	switch {
	case !found && err == nil:
		// Retried by hand or delivered meanwhile: nothing left to send.
		s.log.InfoContext(ctx, "alert_redelivery_skipped", "channel_id", p.ChannelID, "alert_id", p.AlertID, "job_id", job.ID)
		return nil
	case result.Delivered:
		s.metrics.AlertDelivery(p.ChannelID, "delivered")
		if err != nil {
			// Delivered but not recorded: the row stays failed and the job
			// completes, so the queue does not send it again.
			s.log.WarnContext(ctx, "alert_redelivery_record_failed", "channel_id", p.ChannelID, "alert_id", p.AlertID, "error", err)
		}
		s.log.InfoContext(ctx, "alert_redelivered", "channel_id", p.ChannelID, "alert_id", p.AlertID, "job_id", job.ID, "attempt", job.Attempts)
		return nil
	case err != nil:
		return queueRetry("storage_unavailable")
	}
	s.metrics.AlertDelivery(p.ChannelID, "retry")
	if result.Permanent {
		return queuePermanent(result.ErrorClass)
	}
	return queueRetry(result.ErrorClass)
}

func (s *Server) fxRefreshQueue() durableQueue {
	return durableQueue{
		name:        fxRefreshQueue,
		description: "Reference-rate fetches, one per refresh slot for the deployment",
		profile:     func(d config.DurableQueuesConfig) config.QueueProfile { return d.FXRefresh },
		ready:       func(c *config.Config) bool { return c.FeatureOn("fx_display") },
		handle:      s.fetchFXRatesJob,
	}
}

// enqueueFXRefresh admits the fetch of the current slot. queued is false
// when the queue is off or refused the job, so the caller fetches itself;
// done says the slot's job already ran.
func (s *Server) enqueueFXRefresh(ctx context.Context, now time.Time) (queued, done bool) {
	if !s.config.Load().Features["durable_queues"] || s.store == nil {
		return false, false
	}
	slot := now.UTC().Truncate(s.config.Load().FX.RefreshEvery()).Unix()
	payload, _ := json.Marshal(map[string]any{"source": ecbSource, "slot": slot})
	bounded, cancel := s.backgroundStoreContext(ctx, 2*time.Second)
	defer cancel()
	job, _, err := s.enqueueDurable(bounded, fxRefreshQueue, ecbSource, "fx:"+ecbSource+":"+strconv.FormatInt(slot, 10), payload)
	if err != nil {
		if !errors.Is(err, errQueuesDisabled) {
			class := "storage_unavailable"
			if errors.Is(err, store.ErrQueueFull) {
				class = "queue_full"
			}
			s.log.WarnContext(ctx, "fx_refresh_queue_refused", "source", ecbSource, "error_class", class)
		}
		return false, false
	}
	// A dead slot is as final as a done one: the next slot tries again.
	return true, job.State == "done" || job.State == "dead"
}

// fetchFXRatesJob fetches and stores the rates of one slot.
func (s *Server) fetchFXRatesJob(ctx context.Context, job store.QueueJob) error {
	if job.Subject != ecbSource {
		return queuePermanent("invalid_payload")
	}
	rates, err := s.fetchECBDaily(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return queueRetry("unreachable")
	}
	if err := s.store.StoreFXRates(ctx, rates); err != nil {
		return queueRetry("storage_unavailable")
	}
	s.reloadFXRates(ctx)
	return nil
}
