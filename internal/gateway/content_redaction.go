package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
)

// Redaction of stored content is an Enterprise feature: the
// detectors live in ee/contentredaction, linked in through internal/eehooks.
// The core calls it on a captured record's plaintext, before encryption,
// and counts what it did.

// contentRedactionCounters are the markers written per entity type, and
// the records stored with part of them unredacted.
type contentRedactionCounters struct {
	mu         sync.Mutex
	markers    map[string]uint64
	incomplete uint64
	failed     uint64
}

func (c *contentRedactionCounters) add(report eehooks.RedactionReport) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.markers == nil {
		c.markers = map[string]uint64{}
	}
	for entity, n := range report.Counts {
		if n > 0 {
			c.markers[entity] += uint64(n)
		}
	}
	if report.Incomplete {
		c.incomplete++
	}
}

func (c *contentRedactionCounters) fail() {
	c.mu.Lock()
	c.failed++
	c.mu.Unlock()
}

func (c *contentRedactionCounters) write(w io.Writer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fmt.Fprintln(w, "# HELP gateway_content_redaction_markers_total Values replaced by a marker in stored content records, by entity type.")
	fmt.Fprintln(w, "# TYPE gateway_content_redaction_markers_total counter")
	entities := make([]string, 0, len(c.markers))
	for e := range c.markers {
		entities = append(entities, e)
	}
	sort.Strings(entities)
	for _, e := range entities {
		fmt.Fprintf(w, "gateway_content_redaction_markers_total{entity=%q} %d\n", e, c.markers[e])
	}
	fmt.Fprintln(w, "# HELP gateway_content_redaction_incomplete_total Records stored with part of their content not redacted: a binary body, or the strict level's service failing (the essential level was applied).")
	fmt.Fprintln(w, "# TYPE gateway_content_redaction_incomplete_total counter")
	fmt.Fprintf(w, "gateway_content_redaction_incomplete_total %d\n", c.incomplete)
	fmt.Fprintln(w, "# HELP gateway_content_redaction_failures_total Records not stored because they could not be redacted.")
	fmt.Fprintln(w, "# TYPE gateway_content_redaction_failures_total counter")
	fmt.Fprintf(w, "gateway_content_redaction_failures_total %d\n", c.failed)
}

// redactStored applies the team's redaction to a record's plaintext. With
// ok false the record must not be stored: a team that asked for redaction
// never gets its content kept in clear.
var errContentRedaction = errors.New("the record could not be redacted")

// final is false for the request side written before the provider call,
// which the full record replaces: it is redacted the same way and counted
// once, with the full record.
func (s *Server) redactStored(ctx context.Context, c *config.Config, p config.ContentCapturePolicy, plain []byte, team, requestID string, final bool) ([]byte, bool) {
	if !c.Features["stored_content_redaction"] || p.Redaction.EffectiveLevel() == config.ContentRedactionOff {
		return plain, true
	}
	if eehooks.RedactStoredContent == nil {
		clear(plain)
		s.contentRedaction.fail()
		s.log.ErrorContext(ctx, "content_capture_failed", "request_id", requestID, "team", team, "reason", "redaction is not in this build")
		return nil, false
	}
	out, report, err := eehooks.RedactStoredContent(ctx, c.ContentCapture.Redaction, p.Redaction, plain)
	// The clear text never outlives the call.
	clear(plain)
	if err != nil {
		s.contentRedaction.fail()
		s.log.ErrorContext(ctx, "content_capture_failed", "request_id", requestID, "team", team, "reason", "redaction failed", "error", err)
		return nil, false
	}
	if !final {
		return out, true
	}
	s.contentRedaction.add(report)
	if report.Incomplete {
		s.log.WarnContext(ctx, "content_redaction_incomplete", "request_id", requestID, "team", team, "level", report.Level, "reason", report.Reason)
	}
	return out, true
}
