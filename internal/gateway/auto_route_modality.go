package gateway

import (
	"encoding/json"
	"slices"

	"github.com/m7gtw/gateway/internal/config"
)

// Modality routing on auto routes (auto_route.modality_routing): the
// strategies read text, so a request carrying an image, audio or a file can
// be routed to an alias whose model cannot take it and fail at the
// provider. With the option on, such a request skips the aliases that
// cannot take its input: the next more capable tier (or the next matching
// route) that can serves it, else the default; with none, it is refused
// before it reaches a provider. A move is per request: nothing of it is
// stored in a trajectory hold.

// inputModalities is a set of the non-text input kinds of a request.
type inputModalities uint8

const (
	modalityImage inputModalities = 1 << iota
	modalityAudio
	modalityFile
)

var modalityNames = []struct {
	bit  inputModalities
	name string
}{{modalityImage, "image"}, {modalityAudio, "audio"}, {modalityFile, "file"}}

func (m inputModalities) names() []string {
	out := []string{}
	for _, n := range modalityNames {
		if m&n.bit != 0 {
			out = append(out, n.name)
		}
	}
	return out
}

// modalityBit is the set member of one input kind, 0 for an unknown name.
func modalityBit(name string) inputModalities {
	for _, n := range modalityNames {
		if n.name == name {
			return n.bit
		}
	}
	return 0
}

// modalityOf maps a content part or block type of the three surfaces to
// its input kind: Chat Completions (image_url, input_audio, file), Messages
// (image, document) and Responses (input_image, input_audio, input_file and
// a computer-use screenshot). A switch on the converted bytes allocates
// nothing.
func modalityOf(kind []byte) inputModalities {
	switch string(kind) {
	case "image_url", "image", "input_image", "computer_screenshot":
		return modalityImage
	case "input_audio":
		return modalityAudio
	case "file", "document", "input_file":
		return modalityFile
	}
	return 0
}

// scanModalities finds the typed parts of a conversation in one pass over
// its bytes, without decoding it: every "type" member names a part, an item
// or a block, wherever it is nested. The value of an "input" member inside
// the conversation (a tool call's own arguments in Messages) is skipped, so
// a tool argument named type is not read as a part. An image or a file is
// passed over as one string, never copied; malformed JSON finds what it
// finds before the break, and the request is refused later by its own
// parser.
func scanModalities(raw []byte) inputModalities {
	var found inputModalities
	typeValue := false
	for i := 0; i < len(raw); {
		if raw[i] != '"' {
			i++
			continue
		}
		end := jsonStringEnd(raw, i)
		if end < 0 {
			break
		}
		text := raw[i+1 : end-1]
		j := end
		for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\n' || raw[j] == '\r') {
			j++
		}
		if j < len(raw) && raw[j] == ':' {
			switch string(text) {
			case "type":
				typeValue = true
				i = j + 1
			case "input":
				typeValue = false
				i = jsonValueEnd(raw, j+1)
			default:
				typeValue = false
				i = j + 1
			}
			continue
		}
		if typeValue {
			found |= modalityOf(text)
		}
		typeValue = false
		i = end
	}
	return found
}

// jsonStringEnd is the index after the closing quote of the string opening
// at start, or -1 when it does not close.
func jsonStringEnd(raw []byte, start int) int {
	for i := start + 1; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return -1
}

// jsonValueEnd is the index after the JSON value starting at or after
// start (strings, objects and arrays skipped whole), or len(raw).
func jsonValueEnd(raw []byte, start int) int {
	depth := 0
	for i := start; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			end := jsonStringEnd(raw, i)
			if end < 0 {
				return len(raw)
			}
			if depth == 0 {
				return end
			}
			i = end - 1
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth <= 0 {
				return i + 1
			}
		case ',':
			if depth == 0 {
				return i
			}
		}
	}
	return len(raw)
}

// requestModalities is the non-text input of a request on one of the
// surfaces an auto route serves, earlier turns and tool results included:
// every turn is sent to the routed model.
func requestModalities(capability string, body map[string]json.RawMessage) inputModalities {
	if capability == "responses" {
		return scanModalities(body["input"])
	}
	return scanModalities(body["messages"])
}

// modalityCheck is one alias the gate looked at, as the routing test shows it.
type modalityCheck struct {
	Route   string `json:"route"`
	Target  string `json:"target"`
	Accepts bool   `json:"accepts"`
	// Source is declared (models[].input_modalities), registry (the
	// model catalogs) or unknown (neither says: the alias is kept).
	Source    string `json:"source"`
	Permitted bool   `json:"permitted"`
}

// modalityOutcome explains what the gate did with a request's input.
type modalityOutcome struct {
	Input []string `json:"input"`
	// From is the route the request was moved away from.
	From    string          `json:"from,omitempty"`
	Checked []modalityCheck `json:"checked"`
	// Refused is set when no alias could serve: no_capable_route (422) or
	// not_permitted (403, an alias takes it but the key may not call it).
	Refused string `json:"refused,omitempty"`
}

// modalityRegistry says what the model catalogs list as a target's input,
// from the resolved prices, without fetching.
type modalityRegistry map[string]resolvedPrice

// modalityRegistry reads the price cache's last resolution, also while a
// changed configuration waits for its own: a target's input is keyed by its
// provider and upstream model, which a configuration edit does not change.
func (s *Server) modalityRegistry(c *config.Config) modalityRegistry {
	s.routePrices(c)
	cache := &s.routePriceCache
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return cache.items
}

// aliasAccepts reports whether an alias takes every kind of input in want,
// and where that answer comes from. A declaration on the alias wins; else
// every target must not be ruled out by the catalogs; an alias neither
// declares nor the catalogs describe is kept, so modality routing never
// turns an unknown model away.
func aliasAccepts(c *config.Config, registry modalityRegistry, alias string, want inputModalities) (bool, string) {
	m, _ := c.ResolveModel(alias)
	if m == nil {
		return false, "unknown"
	}
	if len(m.InputModalities) > 0 {
		for _, n := range modalityNames {
			if want&n.bit != 0 && !slices.Contains(m.InputModalities, n.name) {
				return false, "declared"
			}
		}
		return true, "declared"
	}
	source := "unknown"
	for _, t := range m.Targets {
		item, ok := registry[priceKey(t.Provider, t.Model)]
		if !ok {
			continue
		}
		for _, n := range modalityNames {
			if want&n.bit == 0 {
				continue
			}
			switch {
			case slices.Contains(item.inputModalities, n.name):
				source = "registry"
			case item.modalitiesListed:
				return false, "registry"
			}
		}
	}
	return true, source
}

// modalityCandidates are the aliases a router can serve with, in the order
// the gate tries them, each with its route name.
func modalityCandidates(a *config.AutoRoute) [][2]string {
	var out [][2]string
	for _, tier := range config.ComplexityTiers {
		if alias := a.Tiers[tier]; alias != "" {
			out = append(out, [2]string{tier, alias})
		}
	}
	for _, r := range a.Routes {
		out = append(out, [2]string{r.Name, r.Target})
	}
	return append(out, [2]string{"default", a.Default})
}

// modalityPrecheck refuses, before any helper call, a request no alias of
// the router can serve: none takes its input, or none of those that do is
// one the key may call.
func (s *Server) modalityPrecheck(c *config.Config, a *config.AutoRoute, want inputModalities, permitted func(string) bool) *modalityOutcome {
	registry := s.modalityRegistry(c)
	capable := false
	checked := []modalityCheck{}
	for _, candidate := range modalityCandidates(a) {
		ok, source := aliasAccepts(c, registry, candidate[1], want)
		allowed := permitted(candidate[1])
		if ok && allowed {
			return nil
		}
		capable = capable || ok
		checked = append(checked, modalityCheck{Route: candidate[0], Target: candidate[1], Accepts: ok, Source: source, Permitted: allowed})
	}
	out := &modalityOutcome{Input: want.names(), Checked: checked, Refused: "no_capable_route"}
	if capable {
		out.Refused = "not_permitted"
	}
	return out
}

// gateModality moves a decision off an alias that cannot take the
// request's input: up the tiers from the decided one, or to the next route
// that passed its threshold, then to the default. It never widens access:
// an alias the key may not call is skipped.
func (s *Server) gateModality(c *config.Config, a *config.AutoRoute, d *autoRouteDecision, want inputModalities, permitted func(string) bool) {
	if want == 0 || d.Target == "" {
		return
	}
	registry := s.modalityRegistry(c)
	out := &modalityOutcome{Input: want.names(), Checked: []modalityCheck{}}
	d.Modality = out
	try := func(route, alias string) bool {
		accepts, source := aliasAccepts(c, registry, alias, want)
		ok := permitted(alias)
		out.Checked = append(out.Checked, modalityCheck{Route: route, Target: alias, Accepts: accepts, Source: source, Permitted: ok})
		return accepts && ok
	}
	if try(d.Route, d.Target) {
		return
	}
	from, current := d.Route, d.Target
	move := func(route, alias string) {
		out.From = from
		d.Route, d.Target, d.Reason = route, alias, "modality_escalation"
		if slices.Contains(config.ComplexityTiers, route) {
			d.Tier = route
		}
	}
	capable := false
	if len(a.Tiers) > 0 {
		// From the tier of the alias that serves, so the walk never goes
		// below it; else from the decided tier, else from the bottom.
		start := -1
		for i, tier := range config.ComplexityTiers {
			if a.Tiers[tier] == current {
				start = i
				break
			}
		}
		if start < 0 {
			start = slices.Index(config.ComplexityTiers, d.Tier)
		}
		for _, tier := range config.ComplexityTiers[max(0, start):] {
			alias := a.Tiers[tier]
			if alias == "" || alias == current {
				continue
			}
			if try(tier, alias) {
				move(tier, alias)
				return
			}
			capable = capable || out.Checked[len(out.Checked)-1].Accepts
		}
	}
	// Semantic: the routes that passed their threshold, best score first.
	order := make([]int, 0, len(d.Scores))
	for i, score := range d.Scores {
		if score.Permitted && score.passed && score.Target != current {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(x, y int) int {
		switch {
		case d.Scores[x].Score > d.Scores[y].Score:
			return -1
		case d.Scores[x].Score < d.Scores[y].Score:
			return 1
		}
		return 0
	})
	for _, i := range order {
		if try(d.Scores[i].Route, d.Scores[i].Target) {
			move(d.Scores[i].Route, d.Scores[i].Target)
			d.Score = d.Scores[i].Score
			return
		}
		capable = capable || out.Checked[len(out.Checked)-1].Accepts
	}
	if a.Default != current {
		if try("default", a.Default) {
			move("default", a.Default)
			if len(a.Tiers) > 0 {
				d.Tier = ""
			}
			return
		}
		capable = capable || out.Checked[len(out.Checked)-1].Accepts
	}
	out.Refused = "no_capable_route"
	if capable {
		out.Refused = "not_permitted"
	}
}
