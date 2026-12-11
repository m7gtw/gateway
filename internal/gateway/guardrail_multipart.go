package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"slices"
	"strings"
)

// guardMultipartInput runs the guardrails on a multipart request (an image
// edit with uploaded files, a transcription): a streamed transcription is
// refused up front when an enforcing output guardrail covers the alias, and
// the prompt field passes the input stage. A mask is written back into the
// same body, every other part kept byte for byte; when that cannot be done
// faithfully the request is refused rather than sent unmasked. It returns
// false when it answered.
func (s *Server) guardMultipartInput(w http.ResponseWriter, r *http.Request, alias, capability string, payload *[]byte, precheck guardrailQuotaPrecheck) bool {
	if !s.current(r).Features["guardrails"] {
		// The stage still admits or refuses guardrails a key adds.
		return s.runInputGuardrails(w, r, []string{alias}, capability, nil, precheck)
	}
	_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	boundary := params["boundary"]
	form, readable := plainFormFields(*payload, boundary, "prompt", "stream")
	if !readable {
		// A field sent twice, encoded or as a file: the provider could read
		// another prompt, or another stream flag, than the gateway.
		id := s.enforcingInputGuardrail(r, []string{alias})
		if all := s.outputGuardrails(r, alias); id == "" && capability == "audio_transcriptions" && len(all) > 0 {
			id = all[0].ID
		}
		if id != "" {
			problem(w, 400, "guardrail_input_unsupported", "Guardrail "+id+" checks this alias: send prompt and stream once each, as plain form fields")
			return false
		}
		return s.runInputGuardrails(w, r, []string{alias}, capability, nil, precheck)
	}
	if stream := strings.ToLower(strings.TrimSpace(form["stream"])); capability == "audio_transcriptions" && stream != "" && stream != "false" && stream != "0" &&
		!s.refuseUninspectedOutput(w, r, alias, capability, nil, true) {
		return false
	}
	prompt, found := form["prompt"]
	if !found {
		return s.runInputGuardrails(w, r, []string{alias}, capability, nil, precheck)
	}
	sent, _ := json.Marshal(prompt)
	body := map[string]json.RawMessage{"prompt": sent}
	if !s.runInputGuardrails(w, r, []string{alias}, capability, body, precheck) {
		return false
	}
	if bytes.Equal(body["prompt"], sent) {
		return true
	}
	var masked string
	out, ok := []byte(nil), json.Unmarshal(body["prompt"], &masked) == nil
	if ok {
		out, ok = spliceFormField(*payload, boundary, "prompt", masked)
	}
	if !ok {
		problem(w, 400, "guardrail_input_unsupported", "A guardrail rewrote the prompt and this multipart body cannot be rewritten part for part; send the request with CRLF line endings")
		return false
	}
	*payload = out
	return true
}

// plainFormFields reads the named fields of a multipart body, unread
// fields skipped. readable is false when one of them is sent twice, with a
// transfer encoding, as a file, or when the body does not parse.
func plainFormFields(payload []byte, boundary string, names ...string) (map[string]string, bool) {
	fields := map[string]string{}
	reader := multipart.NewReader(bytes.NewReader(payload), boundary)
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			return fields, true
		}
		if err != nil {
			return nil, false
		}
		name := part.FormName()
		wanted := false
		for _, n := range names {
			wanted = wanted || n == name
		}
		if !wanted {
			continue
		}
		if _, repeated := fields[name]; repeated || part.FileName() != "" || !plainPartHeader(part.Header) {
			return nil, false
		}
		value, err := io.ReadAll(part)
		if err != nil {
			return nil, false
		}
		fields[name] = string(value)
	}
}

// spliceFormField replaces the content of the one part named name with
// value in the raw body, leaving every other byte, the boundary and the
// part headers as they came. The result is parsed again and compared part
// by part with the original; ok is false when it differs anywhere but in
// that part's content, or when the body is not laid out with CRLF lines.
func spliceFormField(payload []byte, boundary, name, value string) ([]byte, bool) {
	delimiter := []byte("\r\n--" + boundary)
	// The first delimiter may open the body without a line break before it.
	data := append([]byte("\r\n"), payload...)
	start, end, matches := -1, -1, 0
	for at := bytes.Index(data, delimiter); at >= 0; {
		after := at + len(delimiter)
		next := bytes.Index(data[after:], delimiter)
		if bytes.HasPrefix(data[after:], []byte("--")) || next < 0 {
			break
		}
		segment := data[after : after+next]
		line := bytes.Index(segment, []byte("\r\n"))
		headerEnd := -1
		if line >= 0 {
			if i := bytes.Index(segment[line:], []byte("\r\n\r\n")); i >= 0 {
				headerEnd = line + i
			}
		}
		if headerEnd < 0 {
			return nil, false
		}
		var headers []byte
		if headerEnd > line {
			headers = segment[line+2 : headerEnd]
		}
		header, err := textproto.NewReader(bufio.NewReader(bytes.NewReader(append(append([]byte{}, headers...), "\r\n\r\n"...)))).ReadMIMEHeader()
		if err != nil {
			return nil, false
		}
		if _, params, err := mime.ParseMediaType(header.Get("Content-Disposition")); err == nil && params["name"] == name {
			matches++
			start, end = after+headerEnd+4, after+next
		}
		at = after + next
	}
	if matches != 1 {
		return nil, false
	}
	// Built by appending: the capacity is not summed from the lengths
	// (CodeQL go/allocation-size-overflow).
	var out []byte
	out = append(append(append(out, data[2:start]...), value...), data[end:]...)
	return out, sameFormBut(payload, out, boundary, name, value)
}

// sameFormBut says whether two multipart bodies carry the same parts, with
// the same headers and contents, except that the part named name holds
// value in the second.
func sameFormBut(original, rewritten []byte, boundary, name, value string) bool {
	before := multipart.NewReader(bytes.NewReader(original), boundary)
	after := multipart.NewReader(bytes.NewReader(rewritten), boundary)
	for {
		a, errA := before.NextRawPart()
		b, errB := after.NextRawPart()
		if errA == io.EOF && errB == io.EOF {
			return true
		}
		if errA != nil || errB != nil {
			return false
		}
		contentA, errA := io.ReadAll(a)
		contentB, errB := io.ReadAll(b)
		if errA != nil || errB != nil || a.FormName() != b.FormName() || !maps.EqualFunc(a.Header, b.Header, slices.Equal[[]string]) {
			return false
		}
		if a.FormName() == name {
			contentA = []byte(value)
		}
		if !bytes.Equal(contentA, contentB) {
			return false
		}
	}
}
