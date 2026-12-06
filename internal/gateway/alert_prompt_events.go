package gateway

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Prompt events (features.prompt_events). The registry's store
// writes record prompt_created, prompt_version_published and
// prompt_deleted in the transaction of the change (store.WithPromptEvents):
// as alert events for the channels that subscribe, and handed back here,
// after the commit, for the alert rules of the prompts signal of the
// prompt's own team or organization and for the event log line. The YAML
// file's new prompts are reported by StartPromptEvents.

// alertSignalCatalog is the fields and metrics of each rule signal; the
// prompts signal is offered with prompt_events on.
func alertSignalCatalog(c *config.Config) map[string]any {
	out := map[string]any{config.AlertSignalRequests: map[string]any{"fields": config.AlertRequestFields, "metrics": config.AlertRequestMetrics}, config.AlertSignalSpans: map[string]any{"fields": config.AlertSpanFields, "metrics": config.AlertSpanMetrics}}
	if c.Features[config.PromptEventsFlag] {
		out[config.AlertSignalPrompts] = map[string]any{"fields": config.AlertPromptFields, "metrics": []string{}, "events": config.PromptEvents}
	}
	if evaltypes.ExperimentTracesOn(c) {
		out[config.AlertSignalExperiments] = map[string]any{"fields": config.AlertExperimentFields, "metrics": []string{}, "events": []string{store.ExperimentFinishedEvent}}
	}
	return out
}

// promptEventContext asks the store writes made with ctx to record their
// prompt events; collect returns them once the write committed. Without
// prompt_events nothing is recorded and collect returns nothing.
func (s *Server) promptEventContext(ctx context.Context, r *http.Request) (context.Context, func() []store.PromptEvent) {
	c := s.current(r)
	if !c.Features[config.PromptEventsFlag] {
		return ctx, func() []store.PromptEvent { return nil }
	}
	stored := map[string]bool{}
	if c.Features["alert_channels"] {
		for _, ch := range c.Alerting.Channels {
			if ch.Disabled {
				continue
			}
			for _, e := range ch.Events {
				for _, p := range config.PromptEvents {
					if e == p {
						stored[e] = true
					}
				}
			}
		}
	}
	path := store.PromptPathConsole
	if session, _ := s.readSession(r); session.Bearer {
		path = store.PromptPathAPI
	}
	ctx = store.WithPromptEvents(ctx, store.PromptEventContext{Stored: stored, Path: path})
	return store.WithPromptEventSink(ctx)
}

// promptEventsRecorded logs each committed event and matches it against
// the realtime rules of the prompts signal: memory only, no I/O.
func (s *Server) promptEventsRecorded(ctx context.Context, events []store.PromptEvent) {
	for _, ev := range events {
		s.log.InfoContext(ctx, "prompt_event", "event", ev.Event, "prompt_id", ev.PromptID, "team_id", ev.Team, "organization_id", ev.Organization, "revision", ev.Revision, "path", ev.Path, "alert_event_id", ev.ID)
		s.observeAlertPromptEvent(ev)
	}
}

// promptAlertField reads a prompt event field the way a rule filters it.
func promptAlertField(ev store.PromptEvent, field string) (string, int64) {
	switch field {
	case "event":
		return ev.Event, 0
	case "prompt_id":
		return ev.PromptID, 0
	case "team":
		return ev.Team, 0
	case "path":
		return ev.Path, 0
	case "revision":
		return "", int64(ev.Revision)
	}
	return "", 0
}

// observeAlertPromptEvent matches one prompt event against the realtime
// rules of the prompts signal. A team or organization rule covers only its
// own teams' prompts (compiledAlertRule.matches).
func (s *Server) observeAlertPromptEvent(ev store.PromptEvent) {
	set := s.alertRules.realtime.Load()
	if set == nil || len(set.prompts) == 0 {
		return
	}
	get := func(field string) (string, int64) { return promptAlertField(ev, field) }
	name := ev.Event + " " + ev.PromptID
	for _, rule := range set.prompts {
		if !rule.matches(ev.Team, get) {
			continue
		}
		group := ""
		if rule.rule.GroupBy != "" {
			group, _ = get(rule.rule.GroupBy)
		}
		s.offerAlertMatch(alertMatch{rule: rule, group: group, sample: store.AlertSample{At: time.Now().UTC(), RequestID: ev.RequestID, Team: ev.Team, Name: corekit.BoundText(name, 200)}})
	}
}

// StartPromptEvents reports, once per process start and whenever the
// configuration's prompt IDs change, the YAML prompts no earlier run
// reported as created (store.ReconcileYAMLPrompts).
func (s *Server) StartPromptEvents(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartPromptEvents")
		defer close(done)
		last := ""
		// The traffic reads' indexes are built in a goroutine of their
		// own: a long CONCURRENTLY build never holds the prompt events,
		// and a failed one is tried again with a growing wait.
		var building atomic.Bool
		indexed := atomic.Bool{}
		var nextTry time.Time
		wait := time.Minute
		for {
			c := s.config.Load()
			if evaltypes.PromptTrackingOn(c) && !indexed.Load() && s.store != nil && !building.Load() && !time.Now().Before(nextTry) {
				building.Store(true)
				go func() {
					defer corekit.RecoverWorker(s.log, "ensurePromptIndexes")
					defer building.Store(false)
					if s.ensurePromptIndexes(ctx) {
						indexed.Store(true)
					}
				}()
				nextTry = time.Now().Add(wait)
				wait = min(2*wait, time.Hour)
			}
			if c.Features[config.PromptEventsFlag] && s.store != nil {
				ids := promptIDSet(c.Prompts)
				if ids != last {
					if s.reconcileYAMLPrompts(ctx, c) {
						last = ids
					}
				}
			} else {
				last = ""
			}
			timer := time.NewTimer(time.Minute)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return done
}

func promptIDSet(prompts []config.PromptDefinition) string {
	out := ""
	for _, p := range prompts {
		out += p.ID + "\x00" + p.Team + "\x01"
	}
	return out
}

// reconcileYAMLPrompts runs one reconciliation; it reports whether it
// completed.
func (s *Server) reconcileYAMLPrompts(ctx context.Context, c *config.Config) bool {
	stored := map[string]bool{}
	if c.Features["alert_channels"] {
		for _, ch := range c.Alerting.Channels {
			for _, e := range ch.Events {
				stored[e] = !ch.Disabled && e == config.PromptCreatedEvent || stored[e]
			}
		}
	}
	rctx, cancel := s.backgroundStoreContext(ctx, 10*time.Second)
	defer cancel()
	rctx = store.WithPromptEvents(rctx, store.PromptEventContext{Stored: stored, Path: store.PromptPathYAML})
	events, err := s.store.ReconcileYAMLPrompts(rctx, c.Prompts)
	if err != nil {
		if ctx.Err() == nil {
			s.log.WarnContext(ctx, "prompt_events_yaml_failed", "error", err)
		}
		return false
	}
	s.promptEventsRecorded(ctx, events)
	return true
}

// promptEventText is the message of a prompt event on a channel.
func promptEventText(name, event, prompt string, d map[string]string) string {
	owner := "team " + d["team"]
	if d["organization"] != "" {
		owner += " (organization " + d["organization"] + ")"
	}
	by := ""
	if d["actor"] != "" {
		by = " by " + d["actor"]
	}
	switch event {
	case config.PromptCreatedEvent:
		return fmt.Sprintf("%s: prompt %s was created in %s through %s%s.", name, prompt, owner, d["path"], by)
	case config.PromptPublishedEvent:
		previous := "no earlier publication"
		if d["previous_revision"] != "" {
			previous = "previously revision " + d["previous_revision"]
		}
		return fmt.Sprintf("%s: prompt %s of %s published revision %s (%s) through %s%s.", name, prompt, owner, d["revision"], previous, d["path"], by)
	}
	return fmt.Sprintf("%s: prompt %s of %s was deleted through %s%s.", name, prompt, owner, d["path"], by)
}

// ensurePromptIndexes builds the indexes of the prompt traffic reads
// once prompt_tracking is on: the partial PostgreSQL indexes,
// CONCURRENTLY. The analytics store gets none: measured at 2 million rows,
// a bloom filter skips no granule (every granule holds requests of every
// prompt) and its reads take a few milliseconds without one
// (https://m7gtw.com/docs/performance/prompt-traffic/). It reports whether the build is
// done; a failed one is logged and tried again on the next tick.
func (s *Server) ensurePromptIndexes(ctx context.Context) bool {
	ictx, cancel := s.backgroundStoreContext(ctx, 30*time.Minute)
	defer cancel()
	ready, err := s.store.EnsurePromptIndexes(ictx)
	if err != nil {
		s.log.WarnContext(ctx, "prompt_index_failed", "engine", "database", "error", err)
		return false
	}
	if ready {
		s.log.InfoContext(ctx, "prompt_indexes_ready")
	}
	return ready
}
