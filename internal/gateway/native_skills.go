package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Provider-native skills are skills the provider runs inside its
// own code-execution container, named in a native Anthropic Messages request
// as container.skills. They are a provider contract, separate from the
// private skill registry (text the gateway distributes and never runs) and
// from development-agent skills. The gateway never uploads registry content
// to a provider, never runs a skill itself and never exposes a provider's
// skill-management API: it only decides, before any send, whether a request
// that names native skills may reach the provider at all.

const maxNativeSkills = 8

var (
	nativeSkillID      = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	nativeSkillVersion = lazyregexp.New(`^(?:latest|[0-9]{1,32})$`)
)

// nativeSkillsRequested reports whether a Messages body names provider-native
// skills, and whether that list has the supported shape: container is a
// container ID string (no skills) or an object whose skills array holds at
// most eight unique {type: anthropic|custom, skill_id, version?} entries.
func nativeSkillsRequested(body map[string]json.RawMessage) (requested, valid bool) {
	raw := bytes.TrimSpace(body["container"])
	if !responseFieldPresent(raw) || raw[0] == '"' {
		return false, true
	}
	var container map[string]json.RawMessage
	if json.Unmarshal(raw, &container) != nil || container == nil {
		// Not an object nor a string: the provider refuses it; skills are
		// not involved, so the existing behavior is unchanged.
		return false, true
	}
	skills := bytes.TrimSpace(container["skills"])
	if !responseFieldPresent(skills) {
		return false, true
	}
	if repeatsMember(raw) {
		return true, false
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(skills, &items) != nil || len(items) == 0 || len(items) > maxNativeSkills {
		return true, false
	}
	seen := map[string]bool{}
	for _, item := range items {
		if item == nil {
			return true, false
		}
		var kind, id, version string
		for name, value := range item {
			var text string
			if json.Unmarshal(value, &text) != nil {
				return true, false
			}
			switch name {
			case "type":
				kind = text
			case "skill_id":
				id = text
			case "version":
				version = text
				if !nativeSkillVersion.MatchString(version) {
					return true, false
				}
			default:
				return true, false
			}
		}
		if (kind != "anthropic" && kind != "custom") || !nativeSkillID.MatchString(id) || seen[kind+"/"+id] {
			return true, false
		}
		seen[kind+"/"+id] = true
	}
	return true, true
}

// admitNativeSkills refuses, before quota, guardrails or any provider call, a
// Messages request whose native skills this gateway does not allow: the
// operator flag is off, the alias is translated (no target outside the native
// Anthropic profile can run them), the list is malformed, or the team plan
// excludes the feature.
func (s *Server) admitNativeSkills(w http.ResponseWriter, r *http.Request, k *config.Key, model *config.Model, body map[string]json.RawMessage) bool {
	requested, valid := nativeSkillsRequested(body)
	if !requested {
		return true
	}
	c := s.current(r)
	if !c.Features["native_skills"] {
		problem(w, 422, "native_skills_disabled", "Provider-native skills (container.skills) require the native_skills feature")
		return false
	}
	if !valid {
		problem(w, 400, "invalid_native_skills", "container.skills must hold 1-8 unique {type: anthropic|custom, skill_id, version?} entries")
		return false
	}
	if translatedAlias(c, model, "messages") {
		problem(w, 422, "native_skills_unsupported", "Provider-native skills run only when every target of the alias is a native Anthropic Messages target")
		return false
	}
	return s.requireFeatureRight(w, r, k, "native_skills")
}
