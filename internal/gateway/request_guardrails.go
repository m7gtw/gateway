package gateway

import (
	"net/http"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// requestGuardrailsHeader names guardrails a key adds to one request
// (features.request_guardrails). It only adds checks: a guardrail
// the configuration already runs keeps running, and none can be removed.
const requestGuardrailsHeader = "X-Gateway-Add-Guardrails"

// maxRequestGuardrails bounds the IDs one request may name.
const maxRequestGuardrails = 8

// requestedGuardrailIDs parses the header: absent is nil; a repeated header,
// an empty or malformed ID, a repetition or too many IDs is not ok.
func requestedGuardrailIDs(r *http.Request) (ids []string, present, ok bool) {
	values := r.Header.Values(requestGuardrailsHeader)
	if len(values) == 0 {
		return nil, false, true
	}
	if len(values) > 1 || len(values[0]) > 600 {
		return nil, true, false
	}
	for _, part := range strings.Split(values[0], ",") {
		id := strings.TrimSpace(part)
		if !config.ValidGuardrailID(id) || slices.Contains(ids, id) {
			return nil, true, false
		}
		ids = append(ids, id)
	}
	if len(ids) > maxRequestGuardrails {
		return nil, true, false
	}
	return ids, true, true
}

// selectableGuardrail finds id among the guardrails a key of team may add
// for every alias.
func selectableGuardrail(c *config.Config, id, team string, aliases []string) bool {
	for _, g := range c.Guardrails {
		if g.ID != id {
			continue
		}
		if !g.SelectableBy(team) {
			return false
		}
		for _, alias := range aliases {
			if !g.AppliesTo(alias) {
				return false
			}
		}
		return true
	}
	return false
}

// admitRequestGuardrails refuses, before any guardrail or provider call, a
// request that names guardrails it may not add. Without the header it
// admits; with the flag off the header is refused rather than ignored, so a
// client never believes a check ran that did not.
func (s *Server) admitRequestGuardrails(w http.ResponseWriter, r *http.Request, c *config.Config, aliases []string) bool {
	ids, present, ok := requestedGuardrailIDs(r)
	if !present {
		return true
	}
	if !c.Features["request_guardrails"] || !c.Features["guardrails"] {
		problem(w, 400, "request_guardrails_disabled", "Adding guardrails per request is disabled")
		return false
	}
	if !ok {
		problem(w, 400, "invalid_request_guardrails", requestGuardrailsHeader+" must list 1-8 distinct guardrail IDs, comma separated")
		return false
	}
	team := ""
	if u := usageFor(r); u != nil {
		team = u.team
	}
	for _, id := range ids {
		if !selectableGuardrail(c, id, team, aliases) {
			problem(w, 403, "guardrail_not_selectable", "A requested guardrail does not exist or this key may not add it to this model")
			return false
		}
	}
	return true
}

// requestAddedGuardrails is the set of guardrails this request added: only
// IDs that pass the same checks as the admission, so a path that did not
// admit the header cannot widen anything.
func (s *Server) requestAddedGuardrails(r *http.Request, c *config.Config, aliases []string) map[string]bool {
	if !c.Features["request_guardrails"] {
		return nil
	}
	ids, present, ok := requestedGuardrailIDs(r)
	if !present || !ok {
		return nil
	}
	team := ""
	if u := usageFor(r); u != nil {
		team = u.team
	}
	added := map[string]bool{}
	for _, id := range ids {
		if selectableGuardrail(c, id, team, aliases) {
			added[id] = true
		}
	}
	return added
}

// playgroundRequestOptionsView is what the Playground may offer a session
// per request: the guardrails it may add and the allowed usage
// tags. Nil with playground_request_options off.
func playgroundRequestOptionsView(c *config.Config, session adminSession) map[string]any {
	if !c.Features["playground"] || !c.Features["playground_request_options"] {
		return nil
	}
	tags := map[string][]string{}
	if c.Features["usage_tags"] {
		for name, values := range c.UsageTags.AllowedValues {
			tags[name] = append([]string{}, values...)
		}
	}
	return map[string]any{"guardrails": selectableGuardrailsView(c, session), "tags": tags}
}

// selectableGuardrailsView lists, for the Playground, the
// guardrails a console session may add: all selectable ones for a global
// administrator, else those whose selectable_teams admit one of the
// session's teams. The gateway still checks the inference key's team.
func selectableGuardrailsView(c *config.Config, session adminSession) []map[string]any {
	out := []map[string]any{}
	if !c.Features["guardrails"] || !c.Features["request_guardrails"] {
		return out
	}
	for _, g := range c.Guardrails {
		if g.Disabled || len(g.SelectableTeams) == 0 {
			continue
		}
		allowed := session.Role == "admin"
		for _, team := range session.TeamIDs {
			allowed = allowed || g.SelectableBy(team)
		}
		if !allowed {
			continue
		}
		stages := g.Stages
		if len(stages) == 0 {
			stages = []string{"input"}
		}
		out = append(out, map[string]any{"id": g.ID, "name": g.Name, "mode": g.Mode, "stages": append([]string{}, stages...), "models": append([]string{}, g.Models...)})
	}
	return out
}
