package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
)

// Moving model aliases are resolved by the configuration when it is
// validated; the request path only reads that answer. What the gateway adds
// is that a resolution is never silent: the first answer of each alias is
// logged once, and every later change, on every replica that publishes it,
// is logged and recorded as the model_follow_changed alert event,
// deduplicated per change and control version so the replicas of one change
// produce one event.

// followChangeEvent is the alert event of a changed resolution.
const followChangeEvent = "model_follow_changed"

// followDetailBytes bounds each alert detail value, so eight of them stay
// under the 2048-byte detail limit of an alert event whatever the IDs.
const followDetailBytes = 200

// noteFollowResolutions compares the moving aliases of a newly published
// configuration with the previous one. previous is nil at boot. initial
// marks the first configuration read from storage after boot: it replaces
// the YAML-only answer, so a difference is the effective first answer of
// this replica (logged as resolved), not a change to alert on; the replicas
// that published the change, or this one before restarting, reported it.
func (s *Server) noteFollowResolutions(previous, next *config.Config, version int64, initial bool) {
	if next == nil {
		return
	}
	before := map[string]config.FollowResolution{}
	if previous != nil {
		for _, r := range previous.FollowResolutions() {
			before[r.Alias] = r
		}
	}
	for _, r := range next.FollowResolutions() {
		old, known := before[r.Alias]
		if known && old.Model == r.Model && old.UpstreamModel == r.UpstreamModel {
			continue
		}
		attrs := []any{"alias", r.Alias, "family", r.Family, "provider", r.Provider, "model", r.Model, "upstream_model", r.UpstreamModel, "serving", r.Serving}
		if r.Model == "" {
			attrs = append(attrs, "reason", r.Reason)
		}
		if !known || initial {
			// A first resolution (boot, a newly declared alias, or the
			// first stored configuration) is a derived setting: logged
			// once, not an alert.
			if r.Model == "" {
				s.log.Warn("model_follow_unresolved", attrs...)
			} else {
				s.log.Info("model_follow_resolved", attrs...)
			}
			continue
		}
		attrs = append(attrs, "previous_model", old.Model, "previous_upstream_model", old.UpstreamModel, "control_version", version)
		s.log.Warn("model_follow_resolution_changed", attrs...)
		// An alert is for a change of what requests reach now: the flags on
		// and the alias enabled after the change (a model that stops
		// qualifying leaves the alias serving nothing, which is reported).
		if !r.Enabled {
			continue
		}
		detail := map[string]string{"family": r.Family, "provider": r.Provider, "model": r.Model, "upstream_model": r.UpstreamModel, "previous_model": old.Model, "previous_upstream_model": old.UpstreamModel, "control_version": strconv.FormatInt(version, 10)}
		if r.Model == "" {
			detail["reason"] = r.Reason
		}
		for k, v := range detail {
			if len(v) > followDetailBytes {
				cut := followDetailBytes - 3
				for cut > 0 && !utf8.RuneStart(v[cut]) {
					cut--
				}
				detail[k] = v[:cut] + "..."
			}
		}
		// The key names the change itself, not a time bucket: every replica
		// publishing the same control version records the same key. The
		// model names are hashed to keep the key short whatever the IDs.
		change := sha256.Sum256([]byte(old.Model + "\x00" + old.UpstreamModel + "\x00" + r.Model + "\x00" + r.UpstreamModel))
		s.recordAlertEventKey(next, followChangeEvent, r.Alias, detail, followChangeEvent+":"+r.Alias+":"+hex.EncodeToString(change[:16])+":"+strconv.FormatInt(version, 10))
	}
}
