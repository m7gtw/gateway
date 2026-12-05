package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Request ceilings inside a Realtime session. The ceiling of the
// session's caller (organization, team, key, end user; the tightest wins,
// as for an HTTP request) is resolved once at the upgrade. A session under
// an output or effort ceiling is capped in three places:
//
//   - the session the provider opens: on session.created the gateway sends
//     its own session.update that lowers the output limit (also "inf", the
//     provider's default) and an effort above the ceiling, before any
//     client event reaches the provider; the client events wait for it,
//     bounded by realtimeCeilingWait, after which the gateway configures the
//     session in the dialect the upgrade asked for;
//   - every client session.update: max_output_tokens (GA) and
//     max_response_output_tokens (beta) above the cap, "inf" or unreadable
//     are lowered, and so is reasoning.effort;
//   - every response.create: the same fields of its response object (the
//     per-response override), and, until the provider has confirmed a
//     session limit within the cap, a limit is added to a response that
//     names none.
//
// A value above the ceiling is lowered, never refused. A limit the
// gateway adds is also kept under the target model's own maximum. An effort
// is only lowered, never added. While a ceiling applies, the session is
// treated as enforced: an event the gateway cannot read is dropped and an
// unreadable direction closes the session, since it could not be capped.

const realtimeCeilingWait = 10 * time.Second

// rtLimitFields are the output limit names of the GA and beta dialects.
var rtLimitFields = []string{"max_output_tokens", "max_response_output_tokens"}

// realtimeCeiling resolves the ceiling of the upgrading caller; it reports
// false after answering 503.
func (s *Server) realtimeCeiling(w http.ResponseWriter, r *http.Request, k *config.Key) (*requestCeiling, bool) {
	if !s.current(r).Features[config.RequestCeilingsFlag] {
		return nil, true
	}
	return s.requestCeilingFor(w, r, k, nil)
}

// initCeiling arms the session's caps; fill is the limit the gateway adds
// (the cap, or the target model's own maximum when lower).
func (rs *rtSession) initCeiling(c *requestCeiling, fill int, r *http.Request) {
	if !c.caps() {
		return
	}
	if c.maxOutput > 0 && (fill <= 0 || fill > c.maxOutput) {
		fill = c.maxOutput
	}
	rs.capped, rs.capFill = c, fill
	rs.capReady, rs.done = make(chan struct{}), make(chan struct{})
	rs.capBeta = strings.Contains(strings.ToLower(strings.Join(r.Header.Values("OpenAI-Beta"), ",")), "realtime=v1")
}

// rtCapLimit lowers one output limit: a whole number from 1 to the cap is
// kept, a larger one becomes the cap, and "inf", null or anything else
// unreadable becomes the fill.
func rtCapLimit(raw json.RawMessage, limit, fill int) (json.RawMessage, bool) {
	if n, ok := wholeNumber(raw); ok {
		if n <= limit {
			return raw, false
		}
		out, _ := json.Marshal(limit)
		return out, true
	}
	out, _ := json.Marshal(fill)
	return out, true
}

// capRTObject caps the output limits and the reasoning effort of a session
// or response object. It reports whether it changed it and whether it
// names an output limit.
func (rs *rtSession) capRTObject(obj map[string]json.RawMessage) (changed, named bool) {
	c := rs.capped
	if c.maxOutput > 0 {
		for _, name := range rtLimitFields {
			raw, ok := obj[name]
			if !ok {
				continue
			}
			named = true
			if v, lowered := rtCapLimit(raw, c.maxOutput, rs.capFill); lowered {
				obj[name], changed = v, true
			}
		}
	}
	if c.effort != "" {
		if raw, ok := obj["reasoning"]; ok {
			if edited, lowered := editObject(raw, func(m map[string]any) bool { return lowerEffortMember(m, "effort", c) }); lowered {
				obj["reasoning"], _ = json.Marshal(edited)
				changed = true
			}
		}
	}
	return changed, named
}

// limitField is the output limit name of the session's dialect. Caller
// holds rs.mu.
func (rs *rtSession) limitField() string {
	if rs.capBeta {
		return "max_response_output_tokens"
	}
	return "max_output_tokens"
}

// capClientEvent rewrites a session.update or response.create under the
// ceiling. It returns the event's new payload and its capped member
// (session or response), or nil when nothing changed.
func (rs *rtSession) capClientEvent(payload []byte, typ string) ([]byte, json.RawMessage) {
	var event map[string]json.RawMessage
	if json.Unmarshal(payload, &event) != nil || event == nil {
		return nil, nil
	}
	member := "session"
	if typ == "response.create" {
		member = "response"
	}
	var obj map[string]json.RawMessage
	if raw, ok := event[member]; ok && json.Unmarshal(raw, &obj) != nil {
		// Not an object: the provider refuses it; nothing to cap.
		return nil, nil
	}
	if obj == nil {
		obj = map[string]json.RawMessage{}
	}
	changed, named := rs.capRTObject(obj)
	rs.mu.Lock()
	switch {
	case typ == "session.update" && named:
		// What the client asks for the session, within the cap, is what a
		// response without its own limit is given until it is confirmed.
		for _, name := range rtLimitFields {
			if n, ok := wholeNumber(obj[name]); ok {
				rs.clientLimit = n
			}
		}
	case typ == "response.create" && !named && rs.capped.maxOutput > 0 && !rs.capConfirmed:
		limit := rs.capFill
		if rs.clientLimit > 0 && rs.clientLimit < limit {
			limit = rs.clientLimit
		}
		obj[rs.limitField()], _ = json.Marshal(limit)
		changed = true
	}
	rs.mu.Unlock()
	if !changed {
		return nil, nil
	}
	event[member], _ = json.Marshal(obj)
	out, err := json.Marshal(event)
	if err != nil {
		return nil, nil
	}
	return out, event[member]
}

// awaitCeiling holds a client event until the gateway has configured the
// session it opened; without a session.created in time, the gateway
// configures it itself.
func (rs *rtSession) awaitCeiling() {
	if rs.capped == nil {
		return
	}
	select {
	case <-rs.capReady:
		return
	default:
	}
	timer := time.NewTimer(rs.s.realtimeState.ceilingWait())
	defer timer.Stop()
	select {
	case <-rs.capReady:
	case <-rs.done:
	case <-timer.C:
		rs.configureSession(nil)
	}
}

// configureSession caps the session the provider opened, once: it reads
// the dialect and the settings from session.created (nil when none came)
// and sends a session.update when the output limit or the effort is above
// the ceiling.
func (rs *rtSession) configureSession(session json.RawMessage) {
	if rs.capped == nil {
		return
	}
	rs.capOnce.Do(func() {
		defer close(rs.capReady)
		c := rs.capped
		var obj map[string]json.RawMessage
		_ = json.Unmarshal(session, &obj)
		rs.mu.Lock()
		if obj != nil {
			if _, beta := obj["max_response_output_tokens"]; beta {
				rs.capBeta = true
			} else if _, ga := obj["max_output_tokens"]; ga {
				rs.capBeta = false
			} else if _, typed := obj["type"]; typed {
				rs.capBeta = false
			}
		}
		field := rs.limitField()
		beta := rs.capBeta
		rs.mu.Unlock()
		var kind string
		_ = json.Unmarshal(obj["type"], &kind)
		if kind == "transcription" {
			// A transcription session creates no responses.
			return
		}
		update := map[string]json.RawMessage{}
		if c.maxOutput > 0 {
			// Absent or "inf" (the provider's default) gets the fill; a
			// larger number, the cap.
			if v, lowered := rtCapLimit(obj[field], c.maxOutput, rs.capFill); lowered {
				update[field] = v
			}
		}
		if c.effort != "" {
			if edited, lowered := editObject(obj["reasoning"], func(m map[string]any) bool { return lowerEffortMember(m, "effort", c) }); lowered {
				update["reasoning"], _ = json.Marshal(edited)
			}
		}
		if len(update) == 0 {
			return
		}
		if !beta {
			// GA requires the session type on every session.update.
			update["type"] = json.RawMessage(`"realtime"`)
		}
		payload, _ := json.Marshal(map[string]any{"type": "session.update", "event_id": "evt_gw_" + corekit.RandomHex(8), "session": update})
		_ = rs.toProvider.text(payload)
		rs.s.log.InfoContext(rs.r.Context(), "realtime_session_capped", "realtime_session_id", rs.id, "ceiling", ceilingHeader(c))
	})
}

// confirmCap records whether a session the provider confirmed keeps its
// output limit within the cap. Caller holds rs.mu.
func (rs *rtSession) confirmCap(f rtSessionFields) {
	if rs.capped == nil || rs.capped.maxOutput <= 0 {
		return
	}
	if limit, set := f.outputLimit(); set {
		rs.capConfirmed = limit != nil && *limit <= int64(rs.capped.maxOutput)
	}
}
