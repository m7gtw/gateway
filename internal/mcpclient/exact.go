package mcpclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
)

// The MCP specification names its members exactly, and encoding/json
// matches a struct field without regard to case: "_Meta" would be read as
// _meta and "Visibility" as visibility. exactMember finds a member of an
// object by its exact name, reading the object in place.

// exactMember returns the value of the member name of the JSON object obj,
// as the decoder would see it with exact names: the last member whose key
// decodes to name. variant reports a key that differs from name only in
// case, which encoding/json would have taken for it. obj is a value the
// caller already decoded, so it is valid JSON; anything but an object has
// no members. A key written without escapes is compared in place, with no
// allocation.
func exactMember(obj []byte, name string) (value []byte, found, variant bool) {
	value, exact, variants, _ := countMember(obj, name)
	return value, exact > 0, variants > 0
}

// countMember is exactMember with counts: how many keys decode to name, and
// how many differ from it only in case. obj may go on past the object: end
// is the index just past its closing brace.
func countMember(obj []byte, name string) (value []byte, exact, variants, end int) {
	i := skipJSONSpace(obj, 0)
	if i >= len(obj) || obj[i] != '{' {
		return nil, 0, 0, i
	}
	i++
	for {
		i = skipJSONSpace(obj, i)
		if i >= len(obj) || obj[i] != '"' {
			return value, exact, variants, min(i+1, len(obj))
		}
		keyEnd := jsonStringEnd(obj, i)
		key := obj[i:keyEnd]
		i = skipJSONSpace(obj, keyEnd)
		if i >= len(obj) || obj[i] != ':' {
			return value, exact, variants, i
		}
		i = skipJSONSpace(obj, i+1)
		start := i
		i = jsonValueEnd(obj, i)
		member := bytes.TrimRight(obj[start:i], " \t\r\n")
		switch exactKey(key, name) {
		case keyExact:
			value = member
			exact++
		case keyVariant:
			variants++
		}
		i = skipJSONSpace(obj, i)
		if i >= len(obj) || obj[i] != ',' {
			return value, exact, variants, min(i+1, len(obj))
		}
		i++
	}
}

const (
	keyOther = iota
	keyExact
	keyVariant
)

// exactKey compares a quoted key with name: exactly, or only without
// regard to case.
func exactKey(quoted []byte, name string) int {
	key := quoted[1 : len(quoted)-1]
	if bytes.IndexByte(key, '\\') >= 0 {
		// An escaped key is the text it decodes to; rare, so decoding it
		// may allocate.
		var text string
		if json.Unmarshal(quoted, &text) != nil {
			return keyOther
		}
		key = []byte(text)
	}
	switch {
	case string(key) == name:
		return keyExact
	case bytes.EqualFold(key, []byte(name)):
		return keyVariant
	}
	return keyOther
}

func skipJSONSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// jsonStringEnd is the index just past the string that starts at b[i].
func jsonStringEnd(b []byte, i int) int {
	for i++; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(b)
}

// jsonValueEnd is the index just past the value that starts at b[i], or
// of the comma or brace that ends a scalar.
func jsonValueEnd(b []byte, i int) int {
	depth := 0
	for ; i < len(b); i++ {
		switch b[i] {
		case '"':
			i = jsonStringEnd(b, i) - 1
			if depth == 0 {
				return i + 1
			}
		case '{', '[':
			depth++
		case '}', ']':
			if depth == 0 {
				return i
			}
			depth--
			if depth == 0 {
				return i + 1
			}
		case ',':
			if depth == 0 {
				return i
			}
		}
	}
	return i
}

// toolsPage is one tools/list result.
type toolsPage struct {
	Tools      []Tool `json:"tools"`
	NextCursor string `json:"nextCursor"`
}

// decodeToolsPage reads a tools/list result with each tool's _meta taken by
// its exact name. encoding/json reads the page once. Only a page where it
// may have taken another key for a tool's _meta is scanned again, once, in
// place, and a member whose key differed in case is replaced.
func decodeToolsPage(value []byte, page *toolsPage) error {
	if e := json.Unmarshal(value, page); e != nil {
		return e
	}
	if !slices.ContainsFunc(page.Tools, func(t Tool) bool { return t.Meta != nil }) || !metaVariantPossible(value) || exactToolsMeta(value, page.Tools) {
		return nil
	}
	// The decoder read more than one array into the same tools, or one
	// under a key spelled another way: read the page again, fixing each tool
	// as the decoder reads it. Only a server that repeats the member pays
	// for it.
	var again struct {
		Tools []exactTool `json:"tools"`
	}
	if e := json.Unmarshal(value, &again); e != nil {
		return e
	}
	if len(again.Tools) != len(page.Tools) {
		return ErrProtocol
	}
	for i := range page.Tools {
		page.Tools[i] = Tool(again.Tools[i])
	}
	return nil
}

var metaName = []byte("meta")

// metaVariantPossible reports whether page may hold a key encoding/json
// takes for _meta that is not _meta: "_meta" spelled in another case, or a
// key written with escapes, so any backslash. Without one, every _meta the
// decoder read is the exact member, and nothing is scanned. m, e, t and a
// fold only to their ASCII capitals, so the check is ASCII; it looks only
// at underscores, which a page has few of.
func metaVariantPossible(page []byte) bool {
	if bytes.IndexByte(page, '\\') >= 0 {
		return true
	}
	for i := 0; ; {
		j := bytes.IndexByte(page[i:], '_')
		if j < 0 {
			return false
		}
		i += j + 1
		if i >= 2 && page[i-2] == '"' && i+len(metaName) < len(page) && page[i+len(metaName)] == '"' && bytes.EqualFold(page[i:i+len(metaName)], metaName) && !bytes.Equal(page[i:i+len(metaName)], metaName) {
			return true
		}
	}
}

// exactToolsMeta fixes the _meta of each of tools, decoded from page, in one
// scan of page. It reports false, and may have fixed some, when the page
// has no tools member, more than one, or one spelled another way.
func exactToolsMeta(page []byte, tools []Tool) bool {
	return scanToolsMember(page, func(b []byte, i int) (int, bool) { return exactToolArray(b, i, tools) })
}

// scanToolsMember scans page, a tools/list result, once in place and hands
// the value of its tools member to array, which returns the index past it
// and whether it held exactly the decoded tools. It reports false when the
// page has no tools member, more than one, or one spelled another way:
// encoding/json may then have read another array than the one scanned.
func scanToolsMember(page []byte, array func(b []byte, i int) (int, bool)) bool {
	i := skipJSONSpace(page, 0) + 1
	seen := false
	for {
		i = skipJSONSpace(page, i)
		if i >= len(page) || page[i] != '"' {
			return seen
		}
		end := jsonStringEnd(page, i)
		kind := exactKey(page[i:end], "tools")
		i = skipJSONSpace(page, end) + 1
		i = skipJSONSpace(page, i)
		switch {
		case kind == keyVariant || kind == keyExact && seen:
			return false
		case kind == keyExact:
			seen = true
			var whole bool
			if i, whole = array(page, i); !whole {
				return false
			}
		default:
			i = jsonValueEnd(page, i)
		}
		i = skipJSONSpace(page, i)
		if i >= len(page) || page[i] != ',' {
			return seen
		}
		i++
	}
}

// exactToolArray fixes tools from the array at b[i], reading each element
// once; it returns the index past the array and whether the array held
// exactly the tools.
func exactToolArray(b []byte, i int, tools []Tool) (int, bool) {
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
		if k < len(tools) && tools[k].Meta != nil && b[i] == '{' {
			meta, exact, variants, n := countMember(b[i:], "_meta")
			exactToolMeta(&tools[k], meta, exact > 0, variants > 0)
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

// exactTool is a tool fixed as it is decoded, for a page whose tools member
// is repeated: each array the decoder reads into a tool is the one its _meta
// is taken from.
type exactTool Tool

func (t *exactTool) UnmarshalJSON(b []byte) error {
	if e := json.Unmarshal(b, (*Tool)(t)); e != nil || t.Meta == nil {
		return e
	}
	meta, found, variant := exactMember(b, "_meta")
	exactToolMeta((*Tool)(t), meta, found, variant)
	return nil
}

// exactToolMeta replaces the _meta encoding/json read for a tool when the
// key it read differed from _meta in case: by the exact member meta, when
// found, or by nothing.
func exactToolMeta(t *Tool, meta []byte, found, variant bool) {
	// A tool with no key of any case named _meta keeps none; a null one
	// still leaves "null".
	if t.Meta == nil || !variant {
		return
	}
	t.Meta = nil
	if found {
		t.Meta = append(json.RawMessage(nil), meta...)
	}
}

// exactMetaMap is the _meta of a resource or a document taken by its exact
// name; decoded is what encoding/json read for it.
func exactMetaMap(b []byte, decoded map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	meta, found, variant := exactMember(b, "_meta")
	if !variant {
		return decoded, nil
	}
	if !found {
		return nil, nil
	}
	var out map[string]json.RawMessage
	if e := json.Unmarshal(meta, &out); e != nil {
		return nil, e
	}
	return out, nil
}

// UnmarshalJSON reads a listed resource with its _meta taken by its exact
// name.
func (r *Resource) UnmarshalJSON(b []byte) error {
	type wire Resource
	if e := json.Unmarshal(b, (*wire)(r)); e != nil {
		return e
	}
	var e error
	r.Meta, e = exactMetaMap(b, r.Meta)
	return e
}

// UnmarshalJSON reads a document with its _meta taken by its exact name.
func (c *ResourceContent) UnmarshalJSON(b []byte) error {
	type wire ResourceContent
	if e := json.Unmarshal(b, (*wire)(c)); e != nil {
		return e
	}
	var e error
	c.Meta, e = exactMetaMap(b, c.Meta)
	return e
}

var jsonNull = []byte("null")

// errUnreadable is a tool's _meta.ui that is not an object.
var errUnreadable = errors.New("MCP Apps metadata is not an object")

// readToolUI reads the members of a tool's _meta.ui the gateway uses, by
// their exact names: a member of the wrong type is an error, and a member
// spelled another way is one the specification does not define.
func readToolUI(member json.RawMessage, ui *toolUI) error {
	if bytes.Equal(member, jsonNull) {
		return nil
	}
	if i := skipJSONSpace(member, 0); i >= len(member) || member[i] != '{' {
		return errUnreadable
	}
	if raw, found, _ := exactMember(member, "resourceUri"); found {
		if e := json.Unmarshal(raw, &ui.ResourceURI); e != nil {
			return e
		}
	}
	if raw, found, _ := exactMember(member, "visibility"); found && !bytes.Equal(raw, jsonNull) {
		var visibility []string
		if e := json.Unmarshal(raw, &visibility); e != nil {
			return e
		}
		ui.Visibility = &visibility
	}
	return nil
}
