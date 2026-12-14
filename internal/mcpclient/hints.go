package mcpclient

import "encoding/json"

// Hint is one boolean annotation of a tool as its server declared it:
// absent, false or true. MCP gives an absent hint a default (readOnlyHint
// false, destructiveHint true), so an absent hint never reads as true.
type Hint uint8

const (
	HintAbsent Hint = iota
	HintFalse
	HintTrue
)

// UnmarshalJSON reads true and false; anything else (null, a string, a
// number) is a hint the server did not declare.
func (h *Hint) UnmarshalJSON(b []byte) error {
	switch string(b) {
	case "true":
		*h = HintTrue
	case "false":
		*h = HintFalse
	default:
		*h = HintAbsent
	}
	return nil
}

// MarshalJSON writes a declared hint as the boolean it was; an absent hint
// is left out by omitzero.
func (h Hint) MarshalJSON() ([]byte, error) {
	switch h {
	case HintTrue:
		return []byte("true"), nil
	case HintFalse:
		return []byte("false"), nil
	}
	return []byte("null"), nil
}

// Hints are the behaviour annotations a server declared for a tool
// (MCP tool annotations). They are what the server says about itself,
// never a guarantee: the gateway reads them only where a decision is
// stricter for them (request replay of a read-only tool).
type Hints struct {
	ReadOnly    Hint `json:"readOnlyHint,omitzero"`
	Destructive Hint `json:"destructiveHint,omitzero"`
}

// Hints are the tool's annotations, read only by a session with SetHints;
// a session without it leaves them absent.
func (t Tool) Hints() Hints { return t.hints }

// SetHints makes Tools read each tool's annotations. A session without it
// decodes a listing exactly as before the gateway read them.
func (c *Client) SetHints(on bool) { c.hints = on }

// readHints reads a listed tool's readOnlyHint and destructiveHint, each
// by its exact name, as a host reads them (encoding/json would also take
// readonlyhint), from the tool as the server wrote it. Annotations that are
// not an object declare nothing: a tool is never refused for them, and
// nothing is inferred from them.
func readHints(tool json.RawMessage) Hints {
	annotations, found, _ := exactMember(tool, "annotations")
	return annotationHints(annotations, found)
}

// annotationHints reads the hints of a tool's annotations member, when the
// tool has one.
func annotationHints(annotations []byte, found bool) Hints {
	var h Hints
	if !found {
		return h
	}
	if v, found, _ := exactMember(annotations, "readOnlyHint"); found {
		_ = h.ReadOnly.UnmarshalJSON(v)
	}
	if v, found, _ := exactMember(annotations, "destructiveHint"); found {
		_ = h.Destructive.UnmarshalJSON(v)
	}
	return h
}

// readPageHints reads the annotations of each of tools, decoded from page,
// from the same element of the tools array encoding/json decoded it from.
// A page with one tools member, spelled exactly, is scanned once in place;
// any other (a repeated or respelled tools member, which only an odd server
// sends) is decoded again, each element as the decoder takes it.
func readPageHints(page []byte, tools []Tool) error {
	if scanToolsMember(page, func(b []byte, i int) (int, bool) { return hintToolArray(b, i, tools) }) {
		return nil
	}
	var again struct {
		Tools []hintedTool `json:"tools"`
	}
	if e := json.Unmarshal(page, &again); e != nil {
		return e
	}
	if len(again.Tools) != len(tools) {
		return ErrProtocol
	}
	for i := range tools {
		tools[i].hints = again.Tools[i].hints
	}
	return nil
}

// hintToolArray reads the hints of tools from the array at b[i], each
// element once; it returns the index past the array and whether the array
// held exactly the tools.
func hintToolArray(b []byte, i int, tools []Tool) (int, bool) {
	if i >= len(b) || b[i] != '[' {
		return jsonValueEnd(b, i), false
	}
	k := 0
	for i++; ; k++ {
		i = skipJSONSpace(b, i)
		if i >= len(b) || b[i] == ']' {
			return i + 1, k == len(tools)
		}
		end := 0
		if k < len(tools) && b[i] == '{' {
			annotations, exact, _, n := countMember(b[i:], "annotations")
			tools[k].hints = annotationHints(annotations, exact > 0)
			end = i + n
		} else {
			end = jsonValueEnd(b, i)
		}
		i = skipJSONSpace(b, end)
		if i < len(b) && b[i] == ',' {
			i++
		}
	}
}

// hintedTool is a listed tool read only for its hints, for a page whose
// tools member is repeated or respelled.
type hintedTool struct{ hints Hints }

func (t *hintedTool) UnmarshalJSON(b []byte) error {
	t.hints = readHints(b)
	return nil
}
