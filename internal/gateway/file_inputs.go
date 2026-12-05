package gateway

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// File inputs on Gemini targets. Gemini tokenizes and bills only the
// slice of a file a part names: a page range and content layers for a
// document, a sheet and cell range for a spreadsheet, and a media
// resolution (https://aistudio.google.com/docs/document-processing,
// https://aistudio.google.com/docs/media-resolution). Slicing is done by
// the provider; the gateway carries the fields.
//
//   - GenerateContent (native) already forwards the body untouched.
//   - gemini_file_inputs maps a Chat Completions file part, and a Responses
//     input_file through the canonical chat format, onto Gemini's own part,
//     in user content and in tool results.
//   - gemini_file_defaults gives the file parts that name no slice or
//     resolution the alias's own (models[].file_defaults), on every route.
//
// A file reference is something the provider reads itself: a gs:// object,
// with the gateway's own credentials, or a Files API URI, a file of the
// provider project every team shares. Both are accepted only under an
// operator prefix (file_inputs.reference_prefixes), and a Files API URI
// never when organizations share the project (see tenant_provider_state.go).

// fileOptions say how the Gemini chat encoder treats file parts; the zero
// value refuses them, as before this change.
type fileOptions struct {
	enabled bool
	// sharedProject says organizations share the provider project, so a
	// Files API URI names a file the gateway cannot attribute.
	sharedProject bool
	prefixes      []string
	// defaults is models[].file_defaults when gemini_file_defaults is on.
	defaults *config.FileDefaults
}

// fileOptionsFor reads the request's file settings for one alias.
func fileOptionsFor(c *config.Config, m *config.Model) fileOptions {
	return fileOptions{enabled: c.Features["gemini_file_inputs"], sharedProject: corekit.OrganizationAdminsEnabled(c), prefixes: c.FileInputs.ReferencePrefixes, defaults: fileDefaultsFor(c, m)}
}

// fileDefaultsFor is the alias's defaults, or nil with the flag off.
func fileDefaultsFor(c *config.Config, m *config.Model) *config.FileDefaults {
	if m == nil || !c.Features["gemini_file_defaults"] {
		return nil
	}
	return m.FileDefaults
}

// The slice fields of a canonical chat file part, in the order refusals
// and reports name them.
var fileSliceFields = []string{"document_metadata", "spreadsheet_metadata", "video_metadata", "resolution"}

var fileResolutionLevels = map[string]string{"low": "MEDIA_RESOLUTION_LOW", "medium": "MEDIA_RESOLUTION_MEDIUM", "high": "MEDIA_RESOLUTION_HIGH", "ultra_high": "MEDIA_RESOLUTION_ULTRA_HIGH"}

// fileMIMETypes names the type of a storage object by its extension, for a
// gs:// reference sent without format: Gemini needs the type to read it.
var fileMIMETypes = map[string]string{
	".pdf": "application/pdf", ".txt": "text/plain", ".md": "text/markdown", ".html": "text/html", ".csv": "text/csv", ".json": "application/json", ".xml": "text/xml",
	".doc": "application/msword", ".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document", ".odt": "application/vnd.oasis.opendocument.text",
	".ppt": "application/vnd.ms-powerpoint", ".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation", ".odp": "application/vnd.oasis.opendocument.presentation",
	".xls": "application/vnd.ms-excel", ".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", ".ods": "application/vnd.oasis.opendocument.spreadsheet",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp", ".gif": "image/gif",
	".mp4": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm", ".mp3": "audio/mpeg", ".wav": "audio/wav", ".flac": "audio/flac", ".ogg": "audio/ogg",
}

// fileKind classifies a MIME type by how Gemini reads and bills it:
// document (pages, as images and text), spreadsheet, image, audio, video,
// or text; "" when the type is not one the provider documents.
func fileKind(mime string) string {
	mime = strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]))
	switch {
	case mime == "application/pdf", mime == "application/msword", mime == "application/vnd.ms-powerpoint",
		strings.HasPrefix(mime, "application/vnd.openxmlformats-officedocument.wordprocessingml."),
		strings.HasPrefix(mime, "application/vnd.openxmlformats-officedocument.presentationml."),
		mime == "application/vnd.oasis.opendocument.text", mime == "application/vnd.oasis.opendocument.presentation":
		return "document"
	case mime == "application/vnd.ms-excel", strings.HasPrefix(mime, "application/vnd.openxmlformats-officedocument.spreadsheetml."), mime == "application/vnd.oasis.opendocument.spreadsheet":
		return "spreadsheet"
	case strings.HasPrefix(mime, "image/"):
		return "image"
	case strings.HasPrefix(mime, "audio/"):
		return "audio"
	case strings.HasPrefix(mime, "video/"):
		return "video"
	case strings.HasPrefix(mime, "text/"), mime == "application/json", mime == "application/xml", mime == "application/rtf", mime == "application/x-javascript", mime == "application/x-python":
		return "text"
	}
	return ""
}

// fileReference reports whether uri is a reference Gemini reads itself
// (ref) and whether this request may send it. A Files API prefix in either
// spelling allows both: /v1/files/ and /v1beta/files/ name the same file.
func fileReference(uri string, opts fileOptions) (ref, allowed bool, why string) {
	if strings.ContainsAny(uri, " \t\r\n?#") {
		return false, false, ""
	}
	for _, prefix := range config.GeminiFilePrefixes {
		id, ok := strings.CutPrefix(uri, prefix)
		if !ok {
			continue
		}
		if id == "" || strings.ContainsAny(id, "/%:@") {
			return true, false, "a Files API reference names one file (…/files/<id>)"
		}
		if opts.sharedProject {
			return true, false, "a Files API URI names a file in the provider project every organization shares; send the file inline instead"
		}
		for _, listed := range opts.prefixes {
			if slices.Contains(config.GeminiFilePrefixes, listed) {
				return true, true, ""
			}
		}
		return true, false, "Files API references are not approved by the operator (file_inputs.reference_prefixes); send the file inline instead"
	}
	if strings.HasPrefix(uri, "gs://") {
		// A path that climbs out of its prefix would defeat the list.
		if strings.Contains(uri, "/../") || strings.HasSuffix(uri, "/..") {
			return true, false, "a storage reference must not contain .. segments"
		}
		for _, listed := range opts.prefixes {
			if strings.HasPrefix(listed, "gs://") && strings.HasPrefix(uri, listed) && len(uri) > len(listed) {
				return true, true, ""
			}
		}
		return true, false, "this storage reference is not under an operator-approved prefix (file_inputs.reference_prefixes); send the file inline instead"
	}
	return false, false, ""
}

// fileSlice is the slice a chat file part asks for, validated.
type fileSlice struct {
	document, spreadsheet, video map[string]any
	resolution                   string
}

// positive reads a JSON integer from 1 to max.
func positive(raw json.RawMessage, max int) (int, bool) {
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	v, err := n.Int64()
	if err != nil || v < 1 || v > int64(max) {
		return 0, false
	}
	return int(v), true
}

// layers reads content_layers in either case and returns Gemini's upper
// case spelling.
func layers(raw json.RawMessage, allowed []string) ([]string, bool) {
	var given []string
	if json.Unmarshal(raw, &given) != nil || len(given) == 0 {
		return nil, false
	}
	out := make([]string, 0, len(given))
	for _, layer := range given {
		lower := strings.ToLower(layer)
		if !slices.Contains(allowed, lower) || slices.Contains(out, strings.ToUpper(lower)) {
			return nil, false
		}
		out = append(out, strings.ToUpper(lower))
	}
	return out, true
}

// parseFileSlice validates the slice fields of a chat file part against
// the documented contract and returns them in Gemini's field names. The
// provider would refuse most of these itself, after the gateway reserved
// and sent; a refusal here costs nothing.
func parseFileSlice(file map[string]json.RawMessage) (fileSlice, error) {
	var out fileSlice
	present := func(name string) bool { return responseFieldPresent(file[name]) }
	if present("document_metadata") {
		var meta map[string]json.RawMessage
		if json.Unmarshal(file["document_metadata"], &meta) != nil || len(meta) == 0 || !onlyKeys(meta, "start_page", "end_page", "content_layers") {
			return out, errors.New("file.document_metadata accepts start_page, end_page and content_layers")
		}
		out.document = map[string]any{}
		start, end := 0, 0
		var ok bool
		if responseFieldPresent(meta["start_page"]) {
			if start, ok = positive(meta["start_page"], config.MaxFilePage); !ok {
				return out, fmt.Errorf("file.document_metadata.start_page must be an integer from 1 to %d", config.MaxFilePage)
			}
			out.document["startPage"] = start
		}
		if responseFieldPresent(meta["end_page"]) {
			if end, ok = positive(meta["end_page"], config.MaxFilePage); !ok || start > end {
				return out, fmt.Errorf("file.document_metadata.end_page must be an integer from 1 to %d, not before start_page", config.MaxFilePage)
			}
			out.document["endPage"] = end
		}
		if responseFieldPresent(meta["content_layers"]) {
			list, ok := layers(meta["content_layers"], config.DocumentLayers)
			if !ok {
				return out, errors.New("file.document_metadata.content_layers lists page_image and page_text, each once")
			}
			out.document["contentLayers"] = list
		}
		if len(out.document) == 0 {
			return out, errors.New("file.document_metadata needs start_page, end_page or content_layers")
		}
	}
	if present("spreadsheet_metadata") {
		var meta map[string]json.RawMessage
		if json.Unmarshal(file["spreadsheet_metadata"], &meta) != nil || len(meta) == 0 || !onlyKeys(meta, "sheet_index", "visible_cells", "content_layers") {
			return out, errors.New("file.spreadsheet_metadata accepts sheet_index, visible_cells and content_layers")
		}
		out.spreadsheet = map[string]any{}
		if responseFieldPresent(meta["sheet_index"]) {
			index, ok := positive(meta["sheet_index"], config.MaxFileSheet)
			if !ok {
				return out, fmt.Errorf("file.spreadsheet_metadata.sheet_index must be an integer from 1 to %d", config.MaxFileSheet)
			}
			out.spreadsheet["sheetIndex"] = index
		}
		if responseFieldPresent(meta["visible_cells"]) {
			var cells string
			if json.Unmarshal(meta["visible_cells"], &cells) != nil || !config.ValidVisibleCells(cells) {
				return out, errors.New("file.spreadsheet_metadata.visible_cells must be an A1-style cell or range such as A1:G40")
			}
			out.spreadsheet["visibleCells"] = cells
		}
		if responseFieldPresent(meta["content_layers"]) {
			list, ok := layers(meta["content_layers"], config.SpreadsheetLayers)
			if !ok {
				return out, errors.New("file.spreadsheet_metadata.content_layers lists data, formulas and visual, each once")
			}
			out.spreadsheet["contentLayers"] = list
		}
		if len(out.spreadsheet) == 0 {
			return out, errors.New("file.spreadsheet_metadata needs sheet_index, visible_cells or content_layers")
		}
	}
	if present("video_metadata") {
		var meta map[string]json.RawMessage
		if json.Unmarshal(file["video_metadata"], &meta) != nil || len(meta) == 0 || !onlyKeys(meta, "start_offset", "end_offset", "fps") {
			return out, errors.New("file.video_metadata accepts start_offset, end_offset and fps")
		}
		out.video = map[string]any{}
		for from, to := range map[string]string{"start_offset": "startOffset", "end_offset": "endOffset"} {
			if !responseFieldPresent(meta[from]) {
				continue
			}
			var offset string
			if json.Unmarshal(meta[from], &offset) != nil || !fileOffset(offset) {
				return out, fmt.Errorf("file.video_metadata.%s must be a duration in seconds such as \"90s\"", from)
			}
			out.video[to] = offset
		}
		if responseFieldPresent(meta["fps"]) {
			var fps float64
			if json.Unmarshal(meta["fps"], &fps) != nil || fps <= 0 || fps > 24 {
				return out, errors.New("file.video_metadata.fps must be a number above 0, up to 24")
			}
			out.video["fps"] = fps
		}
	}
	if present("resolution") {
		if json.Unmarshal(file["resolution"], &out.resolution) != nil || fileResolutionLevels[out.resolution] == "" {
			return out, errors.New("file.resolution must be low, medium, high or ultra_high")
		}
	}
	return out, nil
}

// fileOffset accepts a protobuf duration in seconds ("90s", "1.5s").
func fileOffset(v string) bool {
	digits, ok := strings.CutSuffix(v, "s")
	if !ok || digits == "" || len(digits) > 12 {
		return false
	}
	dot := false
	for i, r := range digits {
		switch {
		case r >= '0' && r <= '9':
		case r == '.' && !dot && i > 0 && i < len(digits)-1:
			dot = true
		default:
			return false
		}
	}
	return true
}

// geminiFilePart maps a canonical chat file part to Gemini's own part:
// inlineData for bytes, fileData for an approved reference, with the slice
// the request names or, where it names none, the alias's default.
func geminiFilePart(raw json.RawMessage, opts fileOptions) (map[string]any, error) {
	var file map[string]json.RawMessage
	if json.Unmarshal(raw, &file) != nil || file == nil {
		return nil, errors.New("a file part needs a file object")
	}
	if !onlyKeys(file, "file_id", "file_url", "file_data", "filename", "format", "document_metadata", "spreadsheet_metadata", "video_metadata", "resolution") {
		return nil, errors.New("a file part accepts file_id, file_url, file_data, filename, format, document_metadata, spreadsheet_metadata, video_metadata and resolution")
	}
	text := func(name string) (string, bool) {
		if !responseFieldPresent(file[name]) {
			return "", true
		}
		var v string
		return v, json.Unmarshal(file[name], &v) == nil && v != ""
	}
	id, ok1 := text("file_id")
	url, ok2 := text("file_url")
	data, ok3 := text("file_data")
	format, ok4 := text("format")
	name, ok5 := text("filename")
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
		return nil, errors.New("file_id, file_url, file_data, filename and format must be non-empty strings")
	}
	sources := 0
	for _, v := range []string{id, url, data} {
		if v != "" {
			sources++
		}
	}
	if sources != 1 {
		return nil, errors.New("a file part needs exactly one of file_id, file_url and file_data")
	}
	slice, err := parseFileSlice(file)
	if err != nil {
		return nil, err
	}
	part := map[string]any{}
	mime := format
	if data != "" {
		encoded := data
		if rest, ok := strings.CutPrefix(data, "data:"); ok {
			declared, payload, found := strings.Cut(rest, ";base64,")
			if !found || declared == "" {
				return nil, errors.New("file_data must be base64 or a base64 data URL")
			}
			if mime == "" {
				mime = declared
			}
			encoded = payload
		}
		if mime == "" {
			mime = fileMIMETypes[strings.ToLower(path.Ext(name))]
		}
		if mime == "" {
			return nil, errors.New("file_data needs its type: a data URL, format, or a filename with a known extension")
		}
		if _, err := base64.StdEncoding.DecodeString(encoded); err != nil || encoded == "" {
			return nil, errors.New("file_data must be base64 or a base64 data URL")
		}
		part["inlineData"] = map[string]any{"mimeType": mime, "data": encoded}
	} else {
		uri := id + url
		ref, allowed, why := fileReference(uri, opts)
		if !ref {
			return nil, errors.New("a file reference on a Gemini target is a gs:// object or a Files API URI (https://generativelanguage.googleapis.com/v1beta/files/<id>); send any other file inline in file_data")
		}
		if !allowed {
			return nil, errors.New(why)
		}
		if mime == "" && strings.HasPrefix(uri, "gs://") {
			if mime = fileMIMETypes[strings.ToLower(path.Ext(uri))]; mime == "" {
				return nil, errors.New("a storage file reference needs format (its MIME type) or a path with a known extension")
			}
		}
		fileData := map[string]any{"fileUri": uri}
		if mime != "" {
			fileData["mimeType"] = mime
		}
		part["fileData"] = fileData
	}
	if fileKind(mime) == "" && mime != "" {
		return nil, fmt.Errorf("file type %q is not one Gemini reads", mime)
	}
	if mime == "" && opts.defaults != nil {
		// Without a type the alias's default slice cannot be chosen, and
		// the cost control would silently not apply.
		return nil, errors.New(fileTypeRequired)
	}
	kind := fileKind(mime)
	// A slice of the wrong kind is refused here: the provider would bill
	// the whole file, or refuse after the reservation.
	if slice.document != nil && kind != "document" && kind != "" {
		return nil, errors.New("file.document_metadata applies to PDF, Word, PowerPoint and OpenDocument files")
	}
	if slice.spreadsheet != nil && kind != "spreadsheet" && kind != "" {
		return nil, errors.New("file.spreadsheet_metadata applies to Excel and OpenDocument spreadsheets")
	}
	if slice.video != nil && kind != "video" && kind != "" {
		return nil, errors.New("file.video_metadata applies to video files")
	}
	if slice.resolution == "ultra_high" && kind != "image" {
		return nil, errors.New("file.resolution ultra_high applies to images only")
	}
	if slice.document != nil {
		part["documentMetadata"] = slice.document
	}
	if slice.spreadsheet != nil {
		part["spreadsheetMetadata"] = slice.spreadsheet
	}
	if slice.video != nil {
		part["videoMetadata"] = slice.video
	}
	if slice.resolution != "" {
		part["mediaResolution"] = map[string]any{"level": fileResolutionLevels[slice.resolution]}
	}
	applyGeminiPartDefaults(part, mime, opts.defaults)
	return part, nil
}

// applyGeminiPartDefaults adds the alias's default slice and resolution to
// a GenerateContent file part that names none, and reports whether it
// changed the part. A value the request names is never replaced.
func applyGeminiPartDefaults(part map[string]any, mime string, d *config.FileDefaults) bool {
	if d == nil {
		return false
	}
	changed := false
	switch kind := fileKind(mime); {
	case kind == "document" && d.Document() && part["documentMetadata"] == nil && part["document_metadata"] == nil:
		meta := map[string]any{}
		if d.StartPage != 0 {
			meta["startPage"] = d.StartPage
		}
		if d.EndPage != 0 {
			meta["endPage"] = d.EndPage
		}
		if len(d.DocumentLayers) > 0 {
			meta["contentLayers"] = upperAll(d.DocumentLayers)
		}
		part["documentMetadata"], changed = meta, true
	case kind == "spreadsheet" && d.Spreadsheet() && part["spreadsheetMetadata"] == nil && part["spreadsheet_metadata"] == nil:
		meta := map[string]any{}
		if d.SheetIndex != 0 {
			meta["sheetIndex"] = d.SheetIndex
		}
		if d.VisibleCells != "" {
			meta["visibleCells"] = d.VisibleCells
		}
		if len(d.SpreadsheetLayers) > 0 {
			meta["contentLayers"] = upperAll(d.SpreadsheetLayers)
		}
		part["spreadsheetMetadata"], changed = meta, true
	}
	// Resolution changes what an image, a page or a video frame costs;
	// audio and text have no resolution.
	if kind := fileKind(mime); d.Resolution != "" && (kind == "document" || kind == "spreadsheet" || kind == "image" || kind == "video") && part["mediaResolution"] == nil && part["media_resolution"] == nil {
		part["mediaResolution"], changed = map[string]any{"level": fileResolutionLevels[d.Resolution]}, true
	}
	return changed
}

func upperAll(in []string) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = strings.ToUpper(v)
	}
	return out
}

// fileTypeRequired refuses a file part without a declared type on an alias
// with defaults.
const fileTypeRequired = "this alias sets file defaults (models[].file_defaults), which need the file's type: declare it (format, mimeType or mime_type)"

// fileDefaultsHeader tells the client the alias's defaults shaped what the
// provider read: a slice the caller did not ask for must never be silent.
const fileDefaultsHeader = "X-Gateway-File-Defaults"

func noteFileDefaults(w http.ResponseWriter, applied int) {
	if applied > 0 {
		w.Header().Set(fileDefaultsHeader, "applied")
	}
}

// withGeminiFileDefaults returns a GenerateContent body whose file parts
// (fileData, or inlineData of a document, spreadsheet, image or video) got
// the alias's defaults where they name none, and how many parts changed.
// The body is re-encoded only when a part changed; every other member
// keeps its bytes. untyped counts the file parts that declare no type: the
// defaults cannot be chosen for them, so the caller refuses the request.
func withGeminiFileDefaults(payload []byte, d *config.FileDefaults) (out []byte, applied, untyped int) {
	if d == nil {
		return payload, 0, 0
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(payload, &body) != nil || body == nil {
		return payload, 0, 0
	}
	// A request-wide resolution is the caller's own choice for every part.
	global := false
	for _, name := range []string{"generationConfig", "generation_config"} {
		var gen map[string]json.RawMessage
		if json.Unmarshal(body[name], &gen) == nil {
			global = global || responseFieldPresent(gen["mediaResolution"]) || responseFieldPresent(gen["media_resolution"])
		}
	}
	if global {
		copy := *d
		copy.Resolution = ""
		d = &copy
	}
	var parts func(raw json.RawMessage, depth int) (json.RawMessage, bool)
	parts = func(raw json.RawMessage, depth int) (json.RawMessage, bool) {
		var list []json.RawMessage
		if depth > 2 || json.Unmarshal(raw, &list) != nil {
			return raw, false
		}
		changed := false
		for i, item := range list {
			var part map[string]any
			decoder := json.NewDecoder(strings.NewReader(string(item)))
			decoder.UseNumber()
			if decoder.Decode(&part) != nil || part == nil {
				continue
			}
			mime, file := "", false
			for _, name := range []string{"fileData", "file_data", "inlineData", "inline_data"} {
				if data, ok := part[name].(map[string]any); ok {
					file = true
					for _, key := range []string{"mimeType", "mime_type"} {
						if v, ok := data[key].(string); ok {
							mime = v
						}
					}
				}
			}
			if file && mime == "" {
				untyped++
			}
			partChanged := file && applyGeminiPartDefaults(part, mime, d)
			// A multimodal function response carries parts of its own.
			for _, name := range []string{"functionResponse", "function_response"} {
				response, ok := part[name].(map[string]any)
				if !ok || response["parts"] == nil {
					continue
				}
				inner, _ := json.Marshal(response["parts"])
				if rewritten, did := parts(inner, depth+1); did {
					response["parts"] = rewritten
					partChanged = true
				}
			}
			if partChanged {
				if file {
					applied++
				}
				list[i], _ = json.Marshal(part)
				changed = true
			}
		}
		if !changed {
			return raw, false
		}
		out, _ := json.Marshal(list)
		return out, true
	}
	var contents []map[string]json.RawMessage
	if json.Unmarshal(body["contents"], &contents) != nil {
		return payload, 0, 0
	}
	changed := false
	for _, content := range contents {
		if rewritten, did := parts(content["parts"], 0); did {
			content["parts"], changed = rewritten, true
		}
	}
	if !changed {
		return payload, 0, untyped
	}
	body["contents"], _ = json.Marshal(contents)
	encoded, err := json.Marshal(body)
	if err != nil {
		return payload, 0, untyped
	}
	return encoded, applied, untyped
}

// chatFileSlices lists, sorted, the slice fields the file parts of a chat
// body name ("file.document_metadata"), and counts the file parts.
func chatFileSlices(messages json.RawMessage) (fields []string, files int) {
	seen := map[string]bool{}
	for _, m := range objects(messages) {
		for _, part := range objects(m["content"]) {
			var file map[string]json.RawMessage
			if stringField(part, "type") != "file" || json.Unmarshal(part["file"], &file) != nil {
				continue
			}
			files++
			for _, name := range fileSliceFields {
				if responseFieldPresent(file[name]) {
					seen["file."+name] = true
				}
			}
		}
	}
	for name := range seen {
		fields = append(fields, name)
	}
	sort.Strings(fields)
	return fields, files
}

// withoutChatFileSlices returns the body with the slice fields removed from
// its file parts: what a target without an equivalent is sent under
// unsupported_parameters: drop. The client's body is never modified.
func withoutChatFileSlices(body map[string]json.RawMessage) map[string]json.RawMessage {
	var messages []map[string]json.RawMessage
	if json.Unmarshal(body["messages"], &messages) != nil {
		return body
	}
	for _, m := range messages {
		var parts []map[string]json.RawMessage
		if json.Unmarshal(m["content"], &parts) != nil {
			continue
		}
		touched := false
		for _, part := range parts {
			var file map[string]json.RawMessage
			if stringField(part, "type") != "file" || json.Unmarshal(part["file"], &file) != nil {
				continue
			}
			for _, name := range fileSliceFields {
				if _, ok := file[name]; ok {
					delete(file, name)
					touched = true
				}
			}
			part["file"], _ = json.Marshal(file)
		}
		if touched {
			m["content"], _ = json.Marshal(parts)
		}
	}
	out := make(map[string]json.RawMessage, len(body))
	for k, v := range body {
		out[k] = v
	}
	out["messages"], _ = json.Marshal(messages)
	return out
}

// planFileSlices applies the alias's unsupported_parameters policy to the
// slice fields of a chat body bound for a target that is not Gemini: no
// other provider slices a file, so sending the part as it is would bill
// the whole file for a request that asked for a few pages. drop removes
// the fields and reports them; refuse (the default) returns the refusal
// naming the first one. With gemini_file_inputs off the body is untouched.
func planFileSlices(c *config.Config, m *config.Model, protocol string, body map[string]json.RawMessage, report *parameterReport) (map[string]json.RawMessage, error) {
	if !c.Features["gemini_file_inputs"] || protocol == "gemini" {
		return body, nil
	}
	fields, _ := chatFileSlices(body["messages"])
	if len(fields) == 0 {
		return body, nil
	}
	if !c.Features["request_parameter_policy"] || !m.DropsUnsupportedParameters() {
		return body, fmt.Errorf("%s is not supported by this provider: only Gemini targets slice a file", fields[0])
	}
	report.unsupported = append(report.unsupported, fields...)
	return withoutChatFileSlices(body), nil
}

// chatFileMIME is the type a canonical chat file part declares: format, a
// data URL, or the extension of its name or storage path.
func chatFileMIME(file map[string]json.RawMessage) string {
	mime := stringField(file, "format")
	if rest, ok := strings.CutPrefix(stringField(file, "file_data"), "data:"); ok && mime == "" {
		mime, _, _ = strings.Cut(rest, ";base64,")
	}
	if mime == "" {
		mime = fileMIMETypes[strings.ToLower(path.Ext(stringField(file, "filename")))]
	}
	for _, name := range []string{"file_id", "file_url"} {
		if uri := stringField(file, name); mime == "" && strings.HasPrefix(uri, "gs://") {
			mime = fileMIMETypes[strings.ToLower(path.Ext(uri))]
		}
	}
	return mime
}

// withChatFileDefaults gives the file parts of a canonical chat body bound
// for a Gemini target the alias's default slice and resolution where they
// name none, in the canonical spelling, and counts the parts it changed.
// It runs before the body is valued and encoded, so the cost is read from
// the request the provider actually receives: a default that turns a
// document into its text layer is priced as text, not as page images.
// The client's body is never modified.
func withChatFileDefaults(body map[string]json.RawMessage, d *config.FileDefaults) (map[string]json.RawMessage, int) {
	if d == nil {
		return body, 0
	}
	var messages []map[string]json.RawMessage
	if json.Unmarshal(body["messages"], &messages) != nil {
		return body, 0
	}
	applied := 0
	for _, m := range messages {
		var parts []map[string]json.RawMessage
		if json.Unmarshal(m["content"], &parts) != nil {
			continue
		}
		changed := false
		for _, part := range parts {
			var file map[string]json.RawMessage
			if stringField(part, "type") != "file" || json.Unmarshal(part["file"], &file) != nil || file == nil {
				continue
			}
			touched := false
			kind := fileKind(chatFileMIME(file))
			switch {
			case kind == "document" && d.Document() && !responseFieldPresent(file["document_metadata"]):
				meta := map[string]any{}
				if d.StartPage != 0 {
					meta["start_page"] = d.StartPage
				}
				if d.EndPage != 0 {
					meta["end_page"] = d.EndPage
				}
				if len(d.DocumentLayers) > 0 {
					meta["content_layers"] = d.DocumentLayers
				}
				file["document_metadata"], _ = json.Marshal(meta)
				touched = true
			case kind == "spreadsheet" && d.Spreadsheet() && !responseFieldPresent(file["spreadsheet_metadata"]):
				meta := map[string]any{}
				if d.SheetIndex != 0 {
					meta["sheet_index"] = d.SheetIndex
				}
				if d.VisibleCells != "" {
					meta["visible_cells"] = d.VisibleCells
				}
				if len(d.SpreadsheetLayers) > 0 {
					meta["content_layers"] = d.SpreadsheetLayers
				}
				file["spreadsheet_metadata"], _ = json.Marshal(meta)
				touched = true
			}
			if d.Resolution != "" && (kind == "document" || kind == "spreadsheet" || kind == "image" || kind == "video") && !responseFieldPresent(file["resolution"]) {
				file["resolution"], _ = json.Marshal(d.Resolution)
				touched = true
			}
			if touched {
				part["file"], _ = json.Marshal(file)
				applied++
				changed = true
			}
		}
		if changed {
			m["content"], _ = json.Marshal(parts)
		}
	}
	if applied == 0 {
		return body, 0
	}
	out := make(map[string]json.RawMessage, len(body))
	for k, v := range body {
		out[k] = v
	}
	out["messages"], _ = json.Marshal(messages)
	return out, applied
}
