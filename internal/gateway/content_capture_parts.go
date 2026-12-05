package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// The parts of a captured record beside its request and answer:
// media kept as attachments (content_capture_media), the model's reasoning
// (content_capture_reasoning) and the structural items of a span
// (span_structural_items), plus the text-only projection the ladder shows
// to a reader without the reasoning and media permissions.

// --- media ---

// contentMediaScheme starts the reference that takes the place of an
// attachment's bytes in a stored body: gateway-media:<id>.
const contentMediaScheme = "gateway-media:"

// contentMediaAnswerRoom is how much of a buffered answer beyond the
// policy's max_bytes the tap keeps while the team's media is captured, so
// an answer that carries an image or audio can be read whole and its media
// moved out. A larger answer is cut as before and keeps no media.
const contentMediaAnswerRoom = 8 << 20

// capturedMedia is an attachment taken out of a body, with its bytes while
// it is to be stored.
type capturedMedia struct {
	ref  evaltypes.ContentMediaRef
	data []byte
}

// contentMediaMaxRefs bounds the attachments one body is searched for,
// stored or not: past it the rest stays in the body as it came, so a body
// made of thousands of tiny data URLs costs a bounded amount of work and
// the record's document stays small.
const contentMediaMaxRefs = 64

// contentMediaType is the media types the store takes: image or audio with
// a plain subtype. The type comes from the client (a data URL, a format
// field), so anything else, a control character included, is left in the
// body rather than written to a column or spliced into a judge's input.
var contentMediaType = lazyregexp.New(`^(image|audio)/[a-z0-9.+-]{1,64}$`)

// mediaExtractor moves images and audio out of a JSON body.
type mediaExtractor struct {
	source string
	limits config.ContentMediaLimits
	stored int
	out    []capturedMedia
}

// mayHoldMedia is a cheap test that spares a text-only body the decoding.
func mayHoldMedia(raw []byte) bool {
	for _, mark := range []string{"base64", "inlineData", "inline_data", "input_audio", `"audio"`, "image_generation_call"} {
		if bytes.Contains(raw, []byte(mark)) {
			return true
		}
	}
	return false
}

// extractMedia returns raw with every inline image and audio replaced by a
// reference, and what it took out. stored counts the attachments the
// record already keeps (the request's, when this is the answer). A body
// that is not JSON, or holds no media, comes back as it was.
func extractMedia(raw []byte, source string, limits config.ContentMediaLimits, stored int) ([]byte, []capturedMedia) {
	if !mayHoldMedia(raw) {
		return raw, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if dec.Decode(&doc) != nil {
		return raw, nil
	}
	x := &mediaExtractor{source: source, limits: limits.Normalized(), stored: stored}
	doc = x.walk(doc)
	if len(x.out) == 0 {
		return raw, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(doc) != nil {
		return raw, nil
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), x.out
}

func (x *mediaExtractor) walk(v any) any {
	switch t := v.(type) {
	case []any:
		for i := range t {
			t[i] = x.walk(t[i])
		}
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		// A fixed order, so the same body always numbers its media alike.
		sort.Strings(keys)
		// {"data": "<base64>", "media_type" | "mimeType" | "mime_type": ...}:
		// a Messages image source, a generateContent inlineData.
		if data, ok := t["data"].(string); ok {
			for _, name := range []string{"media_type", "mimeType", "mime_type"} {
				if mime, ok := t[name].(string); ok && mediaKind(mime) != "" {
					if ref, ok := x.take(mime, data); ok {
						t["data"] = ref
					}
					// One attachment, whatever the number of type fields.
					break
				}
			}
		}
		// A generated image of the Responses API.
		if kind, _ := t["type"].(string); kind == "image_generation_call" {
			if data, ok := t["result"].(string); ok && data != "" {
				format, _ := t["output_format"].(string)
				if !contentMediaType.MatchString("image/" + strings.ToLower(format)) {
					format = "png"
				}
				if ref, ok := x.take("image/"+format, data); ok {
					t["result"] = ref
				}
			}
		}
		for _, k := range keys {
			switch child := t[k].(type) {
			case string:
				if mime, data, ok := mediaDataURL(child); ok {
					if ref, ok := x.take(mime, data); ok {
						t[k] = ref
					}
				}
			case map[string]any:
				// {"input_audio": {"data", "format"}} of a request and
				// {"audio": {"data", ...}} of a Chat Completions answer.
				if data, ok := child["data"].(string); ok && (k == "input_audio" || k == "audio") && data != "" && !strings.HasPrefix(data, contentMediaScheme) {
					format, _ := child["format"].(string)
					if !contentMediaType.MatchString("audio/" + strings.ToLower(format)) {
						format = "unknown"
					}
					if ref, ok := x.take("audio/"+format, data); ok {
						child["data"] = ref
					}
				}
				t[k] = x.walk(child)
			default:
				t[k] = x.walk(child)
			}
		}
	}
	return v
}

// mediaKind is image or audio for a media type the store keeps.
func mediaKind(mime string) string {
	mime = strings.ToLower(mime)
	switch {
	case strings.HasPrefix(mime, "image/"):
		return "image"
	case strings.HasPrefix(mime, "audio/"):
		return "audio"
	}
	return ""
}

// mediaDataURL splits data:<image|audio type>;base64,<data>.
func mediaDataURL(v string) (mime, data string, ok bool) {
	if !strings.HasPrefix(v, "data:") {
		return "", "", false
	}
	head, data, found := strings.Cut(v[len("data:"):], ",")
	if !found || !strings.HasSuffix(head, ";base64") {
		return "", "", false
	}
	mime, _, _ = strings.Cut(head, ";")
	return mime, data, mediaKind(mime) != ""
}

// take decodes one attachment and answers the reference that replaces it.
// What cannot be decoded, is of no accepted type, or comes after the bound
// on references stays where it was. An attachment larger than the item
// bound is named by its type and size without being decoded.
func (x *mediaExtractor) take(mime, encoded string) (string, bool) {
	mime = strings.ToLower(mime)
	if strings.HasPrefix(encoded, contentMediaScheme) || !contentMediaType.MatchString(mime) || len(x.out) >= contentMediaMaxRefs {
		return "", false
	}
	m := capturedMedia{ref: evaltypes.ContentMediaRef{ID: "cm_" + corekit.RandomHex(16), Source: x.source, Kind: mediaKind(mime), ContentType: mime}}
	if size := base64.RawStdEncoding.DecodedLen(len(strings.TrimRight(encoded, "="))); size > x.limits.MaxItemBytes {
		m.ref.Bytes, m.ref.Reason = size, "item_too_large"
		x.out = append(x.out, m)
		return contentMediaScheme + m.ref.ID, true
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		if data, err = base64.RawStdEncoding.DecodeString(encoded); err != nil {
			return "", false
		}
	}
	if len(data) == 0 {
		return "", false
	}
	sum := sha256.Sum256(data)
	m.ref.Bytes, m.ref.SHA256 = len(data), hex.EncodeToString(sum[:])
	switch {
	case len(data) > x.limits.MaxItemBytes:
		m.ref.Reason = "item_too_large"
	case x.stored >= x.limits.MaxItems:
		m.ref.Reason = "record_limit"
	default:
		m.ref.Stored, m.data = true, data
		x.stored++
	}
	x.out = append(x.out, m)
	return contentMediaScheme + m.ref.ID, true
}

// --- reasoning ---

// answerReasoning is the reasoning of a buffered answer in the API the
// client called: reasoning_content (or reasoning) of a Chat Completions
// message, the thinking blocks of a Messages answer, the reasoning items
// of a Responses answer and the thought parts of a generateContent one.
func answerReasoning(operation string, body []byte) string {
	var b strings.Builder
	switch operation {
	case "chat":
		var resp struct {
			Choices []struct {
				Message struct {
					ReasoningContent string          `json:"reasoning_content"`
					Reasoning        json.RawMessage `json:"reasoning"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(body, &resp) != nil || len(resp.Choices) == 0 {
			return ""
		}
		m := resp.Choices[0].Message
		b.WriteString(m.ReasoningContent)
		if m.ReasoningContent == "" {
			var text string
			if json.Unmarshal(m.Reasoning, &text) == nil {
				b.WriteString(text)
			}
		}
	case "messages":
		var resp struct {
			Content []struct {
				Type     string `json:"type"`
				Thinking string `json:"thinking"`
			} `json:"content"`
		}
		if json.Unmarshal(body, &resp) != nil {
			return ""
		}
		for _, part := range resp.Content {
			if part.Type == "thinking" {
				b.WriteString(part.Thinking)
			}
		}
	case "responses":
		var resp struct {
			Output []struct {
				Type    string `json:"type"`
				Summary []struct {
					Text string `json:"text"`
				} `json:"summary"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
		}
		if json.Unmarshal(body, &resp) != nil {
			return ""
		}
		for _, item := range resp.Output {
			if item.Type != "reasoning" {
				continue
			}
			for _, part := range item.Summary {
				b.WriteString(part.Text)
			}
			for _, part := range item.Content {
				if part.Type == "reasoning_text" {
					b.WriteString(part.Text)
				}
			}
		}
	case "generate_content":
		var resp struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if json.Unmarshal(body, &resp) != nil || len(resp.Candidates) == 0 {
			return ""
		}
		for _, part := range resp.Candidates[0].Content.Parts {
			if part.Thought {
				b.WriteString(part.Text)
			}
		}
	}
	return b.String()
}

// --- the text-only projection ---

// The projection is an allowlist: a reader without the reasoning or the
// media permission is shown the parts and the message fields this code
// knows to be text or tool traffic, and a mark in place of everything
// else. A part type or a field a provider adds tomorrow is withheld until
// it is classified here, never shown by default.

// textParts are the content part types that are text or tool traffic.
var textParts = map[string]bool{
	"text": true, "input_text": true, "output_text": true, "refusal": true, "message": true,
	"tool_use": true, "tool_result": true, "function_call": true, "function_call_output": true, "function": true,
}

// mediaParts and reasoningParts are the part types of each permission.
var mediaParts = map[string]bool{
	"image_url": true, "input_image": true, "image": true, "input_audio": true, "audio": true, "output_audio": true,
	"file": true, "input_file": true, "document": true, "video": true, "video_url": true, "image_generation_call": true,
}

var reasoningParts = map[string]bool{
	"thinking": true, "redacted_thinking": true, "reasoning": true, "reasoning_text": true, "summary_text": true,
	"reasoning.text": true, "reasoning.summary": true, "reasoning.encrypted": true,
}

// messageFields are the fields of a message, or of a Responses item, that
// are text or tool traffic; mediaMessageFields and reasoningMessageFields the ones of
// each permission. Any other field is dropped.
var messageFields = map[string]bool{
	"role": true, "content": true, "parts": true, "name": true, "type": true, "id": true, "status": true, "text": true,
	"tool_calls": true, "tool_call_id": true, "function_call": true, "call_id": true, "arguments": true, "input": true, "output": true,
	"tool_use_id": true, "is_error": true, "refusal": true, "function": true, "index": true,
	"functionCall": true, "functionResponse": true, "function_response": true, "args": true, "response": true,
}

var mediaMessageFields = map[string]bool{"audio": true, "image_url": true, "input_audio": true, "source": true, "file": true, "inlineData": true, "inline_data": true, "fileData": true, "file_data": true}

var reasoningMessageFields = map[string]bool{
	"reasoning_content": true, "reasoning": true, "reasoning_details": true, "thinking": true, "signature": true, "summary": true,
	"thought": true, "thoughtSignature": true, "thought_signature": true, "encrypted_content": true,
}

// projectMessages returns a list of messages as the session may read it:
// media parts and reasoning are replaced by a mark that says what was
// there unless the access holds their permission. With both it is the list
// as stored.
func projectMessages(input json.RawMessage, a contentAccess) json.RawMessage {
	if a.Media && a.Reasoning || len(input) == 0 {
		return input
	}
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.UseNumber()
	var doc any
	if dec.Decode(&doc) != nil {
		// Not a list this code can read: nothing is shown rather than all.
		return json.RawMessage(`[]`)
	}
	list, ok := doc.([]any)
	if !ok {
		return json.RawMessage(`[]`)
	}
	for i := range list {
		list[i] = projectPart(list[i], a)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(list) != nil {
		return json.RawMessage(`[]`)
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

func withheld(kind string) map[string]any {
	return map[string]any{"type": "withheld", "kind": kind}
}

// partClass says which permission a message or part object needs: "" for
// text and tool traffic, media, reasoning, or other for a type this code
// does not know.
func partClass(t map[string]any) string {
	if thought, _ := t["thought"].(bool); thought {
		return "reasoning"
	}
	for _, field := range []string{"inlineData", "inline_data", "fileData", "file_data"} {
		if _, ok := t[field]; ok {
			return "media"
		}
	}
	kind, typed := t["type"].(string)
	switch {
	case !typed, textParts[kind]:
		return ""
	case mediaParts[kind]:
		return "media"
	case reasoningParts[kind]:
		return "reasoning"
	}
	return "other"
}

// projectPart narrows one message, Responses item or content part.
func projectPart(v any, a contentAccess) any {
	switch t := v.(type) {
	case []any:
		for i := range t {
			t[i] = projectPart(t[i], a)
		}
	case string:
		// A data URL or a media reference outside a typed part.
		if !a.Media && (strings.HasPrefix(t, contentMediaScheme) || strings.HasPrefix(t, "data:")) {
			return "[withheld: media]"
		}
	case map[string]any:
		switch class := partClass(t); {
		case class == "media" && !a.Media, class == "reasoning" && !a.Reasoning, class == "other":
			return withheld(class)
		case class == "media" || class == "reasoning":
			// Held: the part as stored.
			return t
		}
		for k, child := range t {
			switch {
			case messageFields[k], mediaMessageFields[k] && a.Media, reasoningMessageFields[k] && a.Reasoning:
				t[k] = projectArgument(k, child, a)
			default:
				delete(t, k)
			}
		}
	}
	return v
}

// projectArgument narrows the value of a kept field. A tool's arguments
// and results are the caller's own JSON, kept whole apart from media
// strings; content lists are parts.
func projectArgument(key string, v any, a contentAccess) any {
	switch key {
	case "arguments", "input", "args", "response", "output":
		if _, isList := v.([]any); !isList {
			return projectStrings(v, a)
		}
	}
	return projectPart(v, a)
}

// projectStrings replaces media strings anywhere in a value.
func projectStrings(v any, a contentAccess) any {
	switch t := v.(type) {
	case []any:
		for i := range t {
			t[i] = projectStrings(t[i], a)
		}
	case map[string]any:
		for k, child := range t {
			t[k] = projectStrings(child, a)
		}
	case string:
		if !a.Media && (strings.HasPrefix(t, contentMediaScheme) || strings.HasPrefix(t, "data:")) {
			return "[withheld: media]"
		}
	}
	return v
}

// importedMessages turns a conversation into what a dataset item may hold:
// text and tool traffic only. A dataset is read by everyone who reads the
// team's evaluations and outlives the record, so it keeps neither
// reasoning nor media, nor a reference to an attachment that will expire;
// each such part becomes a text part saying what was left out, which a
// provider accepts when the item is run.
func importedMessages(input json.RawMessage) json.RawMessage {
	out := projectMessages(input, contentAccess{Sent: true})
	if !bytes.Contains(out, []byte(`"withheld"`)) {
		return out
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.UseNumber()
	var doc any
	if dec.Decode(&doc) != nil {
		return json.RawMessage(`[]`)
	}
	var walk func(any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
		case map[string]any:
			if kind, _ := t["type"].(string); kind == "withheld" {
				what, _ := t["kind"].(string)
				return map[string]any{"type": "text", "text": "[" + what + " not imported]"}
			}
			for k, child := range t {
				t[k] = walk(child)
			}
		}
		return v
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(walk(doc)) != nil {
		return json.RawMessage(`[]`)
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// --- structural items ---

// spanStructure is the shape of a conversation, without any of its text:
// counts, role initials, tool names and attachment types. Every list and
// string is bounded.
type spanStructure struct {
	Messages      int            `json:"messages"`
	Roles         string         `json:"roles"`
	RoleCounts    map[string]int `json:"role_counts"`
	ToolsDeclared int            `json:"tools_declared"`
	ToolNames     []string       `json:"tool_names,omitempty"`
	ToolCalls     int            `json:"tool_calls"`
	ToolCallNames []string       `json:"tool_call_names,omitempty"`
	Attachments   map[string]int `json:"attachments,omitempty"`
	// FileSlices counts the file parts that name a slice or a resolution:
	// how many files the provider was asked to read in part.
	FileSlices int              `json:"file_slices,omitempty"`
	Tokens     map[string]int64 `json:"tokens,omitempty"`
}

// structureSliceFields are the members that slice a file part, in every
// dialect's spelling: beside a Gemini part, inside a chat file object, or
// flat on a Responses input_file or an Interactions block.
var structureSliceFields = []string{"documentMetadata", "document_metadata", "spreadsheetMetadata", "spreadsheet_metadata", "videoMetadata", "video_metadata", "mediaResolution", "media_resolution", "resolution", "processing"}

func structureSliced(part map[string]json.RawMessage) bool {
	for _, name := range structureSliceFields {
		if responseFieldPresent(part[name]) {
			return true
		}
	}
	return false
}

const (
	structureMaxRoles     = 32
	structureMaxToolNames = 16
	structureMaxNameBytes = 64
)

// structureRoles maps a role to the initial the shape is written with;
// anything else is "o", so the set of values stays closed.
var structureRoles = map[string]string{"system": "s", "developer": "d", "user": "u", "assistant": "a", "model": "a", "tool": "t", "function": "t"}

var structureRoleNames = map[string]string{"s": "system", "d": "developer", "u": "user", "a": "assistant", "t": "tool", "o": "other"}

type structureBuilder struct {
	out       spanStructure
	roles     strings.Builder
	tools     map[string]bool
	toolCalls map[string]bool
}

func (b *structureBuilder) role(role string) {
	initial, ok := structureRoles[role]
	if !ok {
		initial = "o"
	}
	b.out.Messages++
	b.out.RoleCounts[structureRoleNames[initial]]++
	switch {
	case b.roles.Len() < structureMaxRoles:
		b.roles.WriteString(initial)
	case b.roles.Len() == structureMaxRoles:
		b.roles.WriteString("+")
	}
}

func (b *structureBuilder) attachment(kind string) {
	if b.out.Attachments == nil {
		b.out.Attachments = map[string]int{}
	}
	b.out.Attachments[kind]++
}

// structureName bounds a tool name to a short identifier; a name that is
// not one (a model may be given anything) is counted and not recorded.
func structureName(name string) string {
	if name == "" || len(name) > structureMaxNameBytes {
		return ""
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == ':' || c == '/') {
			return ""
		}
	}
	return name
}

func (b *structureBuilder) tool(name string) {
	b.out.ToolsDeclared++
	if name = structureName(name); name != "" && len(b.tools) < structureMaxToolNames {
		b.tools[name] = true
	}
}

func (b *structureBuilder) call(name string) {
	b.out.ToolCalls++
	if name = structureName(name); name != "" && len(b.toolCalls) < structureMaxToolNames {
		b.toolCalls[name] = true
	}
}

// part classifies one content part by its type or, for generateContent,
// by what it carries.
func (b *structureBuilder) part(part map[string]json.RawMessage) {
	var kind string
	_ = json.Unmarshal(part["type"], &kind)
	switch kind {
	case "image_url", "input_image", "image":
		b.attachment("image")
	case "input_audio", "audio":
		b.attachment("audio")
	case "file", "input_file", "document":
		b.attachment("file")
		var file map[string]json.RawMessage
		if json.Unmarshal(part["file"], &file) != nil {
			file = nil
		}
		if structureSliced(part) || structureSliced(file) {
			b.out.FileSlices++
		}
	case "video", "video_url":
		b.attachment("video")
	case "tool_use":
		var name string
		_ = json.Unmarshal(part["name"], &name)
		b.call(name)
	}
	for _, field := range []string{"inlineData", "inline_data", "fileData", "file_data"} {
		raw, ok := part[field]
		if !ok || kind != "" {
			continue
		}
		var data struct {
			MimeType  string `json:"mimeType"`
			MimeType2 string `json:"mime_type"`
		}
		_ = json.Unmarshal(raw, &data)
		mime := strings.ToLower(data.MimeType + data.MimeType2)
		switch {
		case strings.HasPrefix(mime, "image/"):
			b.attachment("image")
		case strings.HasPrefix(mime, "audio/"):
			b.attachment("audio")
		case strings.HasPrefix(mime, "video/"):
			b.attachment("video")
		default:
			b.attachment("file")
		}
		if structureSliced(part) {
			b.out.FileSlices++
		}
	}
	if raw, ok := part["functionCall"]; ok {
		var call struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &call)
		b.call(call.Name)
	}
}

func (b *structureBuilder) message(m map[string]json.RawMessage) {
	var role, kind string
	_ = json.Unmarshal(m["role"], &role)
	_ = json.Unmarshal(m["type"], &kind)
	switch kind {
	// Responses items that are not messages.
	case "function_call":
		var name string
		_ = json.Unmarshal(m["name"], &name)
		b.call(name)
		role = "assistant"
	case "function_call_output":
		role = "tool"
	}
	b.role(role)
	var calls []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(m["tool_calls"], &calls) == nil {
		for _, c := range calls {
			b.call(c.Function.Name)
		}
	}
	for _, field := range []string{"content", "parts"} {
		var parts []map[string]json.RawMessage
		if json.Unmarshal(m[field], &parts) == nil {
			for _, p := range parts {
				b.part(p)
			}
		}
	}
}

// structureOf reads the shape of a request body in one of the four
// dialects. Nothing it returns is text of the conversation.
func structureOf(dialect string, body map[string]json.RawMessage) *spanStructure {
	b := &structureBuilder{out: spanStructure{RoleCounts: map[string]int{}}, tools: map[string]bool{}, toolCalls: map[string]bool{}}
	list := func(field string) {
		var items []map[string]json.RawMessage
		if json.Unmarshal(body[field], &items) == nil {
			for _, m := range items {
				b.message(m)
			}
		}
	}
	lead := func(field string) {
		if raw, ok := body[field]; ok && string(raw) != "null" {
			b.role("system")
		}
	}
	switch dialect {
	case "chat":
		list("messages")
	case "messages":
		lead("system")
		list("messages")
	case "responses":
		lead("instructions")
		var text string
		if json.Unmarshal(body["input"], &text) == nil {
			b.role("user")
		} else {
			list("input")
		}
	case "generate_content":
		lead("systemInstruction")
		lead("system_instruction")
		list("contents")
	default:
		return nil
	}
	var tools []map[string]json.RawMessage
	if json.Unmarshal(body["tools"], &tools) == nil {
		for _, t := range tools {
			var declared []struct {
				Name string `json:"name"`
			}
			// generateContent: {"functionDeclarations": [...]}.
			if raw, ok := t["functionDeclarations"]; ok && json.Unmarshal(raw, &declared) == nil {
				for _, d := range declared {
					b.tool(d.Name)
				}
				continue
			}
			var fn struct {
				Name string `json:"name"`
			}
			var name string
			_ = json.Unmarshal(t["function"], &fn)
			_ = json.Unmarshal(t["name"], &name)
			if fn.Name != "" {
				name = fn.Name
			}
			b.tool(name)
		}
	}
	b.out.Roles = b.roles.String()
	b.out.ToolNames, b.out.ToolCallNames = sortedNames(b.tools), sortedNames(b.toolCalls)
	return &b.out
}

func sortedNames(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// noteStructure records the shape of the request on its usage state, for
// the request span, with span_structural_items. It reads the body the
// input stage let through; a request refused before it has none.
func (s *Server) noteStructure(r *http.Request, dialect string, body map[string]json.RawMessage) {
	// The tools the request offered, counted (query_tool_fields).
	s.noteToolsOffered(r, dialect, body)
	// The agent's instructions and tools, hashed (agent_insights).
	s.noteAgentManifest(r, dialect, body)
	if body == nil || !s.current(r).Features["span_structural_items"] {
		return
	}
	if u := usageFor(r); u != nil {
		u.structure = structureOf(dialect, body)
	}
}

// structureTokens is the token split of the request, as far as the
// provider reported it.
func structureTokens(u *usageState) map[string]int64 {
	out := map[string]int64{}
	for name, v := range map[string]*int64{"input": u.inputTokens, "output": u.outputTokens, "cached_input": u.cachedInput, "reasoning": u.reasoningTokens, "cache_write": u.cacheWriteTokens} {
		if v != nil {
			out[name] = *v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// structureSpanAttributes are the exported server span's structural
// attributes: scalars only, the names joined, all bounded.
func structureSpanAttributes(u *usageState) map[string]any {
	st := u.structure
	if st == nil {
		return nil
	}
	out := map[string]any{
		"gateway.structure.messages": st.Messages, "gateway.structure.roles": st.Roles,
		"gateway.structure.tools_declared": st.ToolsDeclared, "gateway.structure.tool_calls": st.ToolCalls,
	}
	for role, n := range st.RoleCounts {
		out["gateway.structure.role."+role] = n
	}
	if len(st.ToolNames) > 0 {
		out["gateway.structure.tool_names"] = strings.Join(st.ToolNames, ",")
	}
	if len(st.ToolCallNames) > 0 {
		out["gateway.structure.tool_call_names"] = strings.Join(st.ToolCallNames, ",")
	}
	for kind, n := range st.Attachments {
		out["gateway.structure.attachments."+kind] = n
	}
	if st.FileSlices > 0 {
		out["gateway.structure.file_slices"] = st.FileSlices
	}
	for name, n := range structureTokens(u) {
		out["gateway.structure.tokens."+name] = n
	}
	return out
}
