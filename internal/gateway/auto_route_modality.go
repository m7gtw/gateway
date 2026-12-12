package gateway

import (
	"bytes"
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

// modalityUnclear marks a part the scan cannot tell is text: a type it does
// not know, or a member that carries media beside no type it knows. It is
// not an input kind and never reaches modality routing, which moves a
// request only for a kind an alias can declare; the request condition on
// images reads it, so a target kept for requests without images is not
// chosen for a part that may be one.
const modalityUnclear inputModalities = 1 << 7

// partTextLimit bounds the member names and type values the scan reads:
// every one it knows is far shorter.
const partTextLimit = 64

// scanModalities is the non-text input a conversation carries, of the
// kinds an alias can declare.
func scanModalities(raw []byte) inputModalities { return scanParts(raw) &^ modalityUnclear }

// scanParts finds the typed parts of a conversation in one pass over its
// bytes, without decoding it: every "type" member names a part, an item
// or a block, wherever it is nested. The value of an "input" member inside
// the conversation (a tool call's own arguments in Messages) is skipped, so
// a tool argument named type is not read as a part. Malformed JSON finds
// what it finds before the break, and the request is refused later by its
// own parser.
//
// Only member names and the value that follows "type" are read, and only
// when short: a prompt, an image or a file is passed over as one string,
// never decoded or copied, whatever escapes it holds. A name or a type
// written with JSON escapes ("ty\u0070e", "image\u005furl") is the same
// string to the provider that decodes the request, so that one short
// string is decoded before it is compared.
func scanParts(raw []byte) inputModalities {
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
		j := end
		for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\n' || raw[j] == '\r') {
			j++
		}
		if j < len(raw) && raw[j] == ':' {
			name, _ := shortJSONText(raw[i:end])
			typeValue = false
			switch string(name) {
			case "type":
				typeValue = true
				i = j + 1
			case "input":
				i = jsonValueEnd(raw, j+1)
			case "image_url", "image", "images", "input_image", "video_url", "video", "audio_url", "media_type", "mime_type", "inline_data", "file_data", "b64_json":
				// A member that carries media, whatever type sits beside it.
				found |= modalityUnclear
				i = j + 1
			default:
				i = j + 1
			}
			continue
		}
		if typeValue {
			kind, short := shortJSONText(raw[i:end])
			found |= partKind(kind, short)
		} else if bytes.HasPrefix(raw[i+1:end-1], []byte("data:image")) {
			found |= modalityUnclear
		}
		typeValue = false
		i = end
	}
	return found
}

// partKind is the input kind of a type value: one an alias can declare,
// nothing for a type that plainly carries no image (text, tool traffic,
// reasoning, citations and the like), and modalityUnclear for any other,
// a type too long to be one of these included.
func partKind(kind []byte, short bool) inputModalities {
	if !short {
		return modalityUnclear
	}
	if known := modalityOf(kind); known != 0 {
		return known
	}
	switch string(kind) {
	case "text", "input_text", "output_text", "refusal", "summary_text", "reasoning_text", "thinking", "redacted_thinking", "reasoning", "compaction",
		"message", "item_reference", "function", "function_call", "function_call_output", "tool", "tool_use", "tool_result", "tool_call",
		"custom", "custom_tool_call", "custom_tool_call_output", "server_tool_use", "web_search_tool_result", "web_search_result", "search_result",
		"web_search_call", "file_search_call", "code_interpreter_call", "mcp_call", "mcp_list_tools", "mcp_approval_request", "mcp_approval_response",
		"local_shell_call", "local_shell_call_output", "shell_call", "shell_call_output", "apply_patch_call", "apply_patch_call_output",
		"computer_call", "computer_call_output", "code_execution_tool_result", "web_fetch_tool_result", "mcp_tool_use", "mcp_tool_result", "ephemeral", "base64", "url", "json_schema", "json_object",
		"char_location", "page_location", "content_block_location", "url_citation", "file_citation", "container_file_citation", "file_path":
		return 0
	}
	return modalityUnclear
}

// shortJSONText is the content of a quoted JSON string as a decoder reads
// it, when it is at most partTextLimit bytes as written; a longer one is
// not read at all (short false). Without a backslash it is the bytes
// between the quotes, returned in place; an escape that does not decode
// leaves them as written, and the request's own parser refuses it later.
func shortJSONText(quoted []byte) (text []byte, short bool) {
	text = quoted[1 : len(quoted)-1]
	if len(text) > partTextLimit {
		return nil, false
	}
	if bytes.IndexByte(text, '\\') < 0 {
		return text, true
	}
	var decoded string
	if json.Unmarshal(quoted, &decoded) != nil {
		return text, true
	}
	return []byte(decoded), true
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
	return requestParts(capability, body) &^ modalityUnclear
}

// requestParts is requestModalities with modalityUnclear kept. On
// Responses a stored prompt's variables are input as well: a variable may
// be an input_image or an input_file.
func requestParts(capability string, body map[string]json.RawMessage) inputModalities {
	if capability == "responses" {
		return scanParts(body["input"]) | scanParts(body["prompt"])
	}
	return scanParts(body["messages"])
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
