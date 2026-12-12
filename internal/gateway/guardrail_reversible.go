package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
)

// Reversible masking (features.guardrail_reversible_masking).
//
// A mask guardrail with reversible: true writes a numbered placeholder
// ([EMAIL_1], [PERSON_2]) in place of each finding of the request, the same
// value always under the same placeholder, and the gateway puts the value
// back in the answer the client receives. The provider, and everything the
// gateway keeps or sends on about the request after its input stage (the
// sent view of a content capture and its answer, the answer cache's key,
// entry and embedding call, spans, logs, request events), see the
// placeholder only. The received view of a content capture is the request
// as the client sent it, by its own policy.
//
// The values live in a placeholderVault that belongs to one request: it is
// reachable only from that request's state and its response writer, it is
// never encoded, stored or logged, and it is gone when the request ends.
//
// What is put back, and where, follows one rule: a value returns only to
// the places of an answer the input stage masks again when the client
// sends that answer back as history, which are its visible text and the
// arguments of its tool calls. Reasoning, refusals and every other field
// keep the placeholder, so a later turn never carries a restored value to
// the provider in a field no guardrail rewrites.
//
// A placeholder is put back only when it is exactly one this request
// issued. One the model changed, shortened or invented stays as the model
// wrote it: the gateway never guesses which value was meant.

const (
	// vaultMaxEntries, vaultMaxValueBytes and vaultMaxBytes bound what one
	// request may keep; a finding past them is masked for good, with
	// [REDACTED:<name>], as it would be without the feature.
	vaultMaxEntries    = 2048
	vaultMaxValueBytes = 2048
	vaultMaxBytes      = 1 << 20
	// vaultMaxReserved bounds the placeholder-shaped texts of a request the
	// vault steps around; a request with more is masked for good.
	vaultMaxReserved = 4096
	// placeholderMaxBytes is the longest placeholder: the brackets, a label
	// of up to 40 characters, the underscore and six digits.
	placeholderMaxBytes = 49
)

// placeholderVault holds the values one request's reversible masks took out
// of it, by the placeholder that stands for each. It is used by the
// request's own goroutine only: the input stage fills it before anything is
// sent, and the answer is restored after.
type placeholderVault struct {
	values map[string]string
	// issued finds the placeholder of a value already seen, by label and
	// value, so one value has one placeholder throughout the request.
	issued map[string]string
	next   map[string]int
	// reserved are placeholder-shaped texts the request itself carries (a
	// placeholder an earlier answer left unrestored, or plain text of that
	// shape): never issued, so they are never mistaken for a value.
	reserved map[string]bool
	bytes    int
	// known lists the values longest first and knownToken the placeholder
	// of each, for maskKnown; rebuilt when the vault grew.
	known      []string
	knownToken map[string]string
	// restored and unrecognized count what the answer carried: placeholders
	// put back, and texts of a placeholder's shape this request never issued.
	restored, unrecognized int
}

func newPlaceholderVault() *placeholderVault {
	return &placeholderVault{values: map[string]string{}, issued: map[string]string{}, next: map[string]int{}, reserved: map[string]bool{}}
}

// placeholderEnd returns the index after the placeholder that starts at
// text[at], or -1: an opening bracket, a label of capitals, digits and
// underscores that starts with a capital, an underscore, a number without a
// leading zero, a closing bracket.
func placeholderEnd(text string, at int) int {
	if at >= len(text) || text[at] != '[' {
		return -1
	}
	end := at + 1
	for end < len(text) && end-at < placeholderMaxBytes {
		c := text[end]
		if c == ']' {
			break
		}
		if !(c >= 'A' && c <= 'Z') && !(c >= '0' && c <= '9') && c != '_' {
			return -1
		}
		end++
	}
	if end >= len(text) || text[end] != ']' {
		return -1
	}
	body := text[at+1 : end]
	digits := len(body)
	for digits > 0 && body[digits-1] >= '0' && body[digits-1] <= '9' {
		digits--
	}
	number := body[digits:]
	if len(number) == 0 || len(number) > 6 || number[0] == '0' || digits < 2 || body[digits-1] != '_' || body[0] < 'A' || body[0] > 'Z' {
		return -1
	}
	return end + 1
}

// placeholderLabel is the label a detector, pattern or entity name gets in
// a placeholder, or "" for a name that does not fit one.
func placeholderLabel(name string) string {
	label := strings.ToUpper(name)
	if len(label) == 0 || len(label) > 40 || label[0] < 'A' || label[0] > 'Z' {
		return ""
	}
	for i := 0; i < len(label); i++ {
		if c := label[i]; !(c >= 'A' && c <= 'Z') && !(c >= '0' && c <= '9') && c != '_' {
			return ""
		}
	}
	return label
}

// reserve notes every placeholder-shaped text of the request that this
// vault did not issue. It is false for a request with too many of them.
func (v *placeholderVault) reserve(body map[string]json.RawMessage) bool {
	for _, raw := range body {
		if !v.reserveText(string(raw)) {
			return false
		}
		// A JSON escape can spell a bracket (\u005b): such a body is read
		// again as the text its strings decode to.
		if bytes.Contains(raw, []byte(`\u00`)) && !v.reserveDecoded(json.NewDecoder(bytes.NewReader(raw))) {
			return false
		}
	}
	return true
}

// reserveDecoded reserves in every string and member name of a JSON value.
func (v *placeholderVault) reserveDecoded(dec *json.Decoder) bool {
	for {
		tok, err := dec.Token()
		if err != nil {
			return true
		}
		if text, ok := tok.(string); ok && !v.reserveText(text) {
			return false
		}
	}
}

// reserveText reserves the placeholder-shaped pieces of one text.
func (v *placeholderVault) reserveText(text string) bool {
	for at := strings.IndexByte(text, '['); at >= 0; {
		step := 1
		if end := placeholderEnd(text, at); end > 0 {
			if token := text[at:end]; !v.holds(token) {
				if len(v.reserved) >= vaultMaxReserved {
					return false
				}
				v.reserved[token] = true
			}
			step = end - at
		}
		next := strings.IndexByte(text[at+step:], '[')
		if next < 0 {
			break
		}
		at += step + next
	}
	return true
}

// placeholder returns what replaces one finding: its placeholder, issued now
// or before, or [REDACTED:<name>] when the vault cannot keep the value.
func (v *placeholderVault) placeholder(name, found string) string {
	label := placeholderLabel(name)
	// A finding that takes in a placeholder written just before (a wider
	// pattern over a masked value) is kept as the text it stood for.
	found = v.replace(found, false, false)
	if label == "" || found == "" || len(found) > vaultMaxValueBytes {
		return "[REDACTED:" + name + "]"
	}
	key := label + "\x00" + found
	if token, ok := v.issued[key]; ok {
		return token
	}
	if len(v.values) >= vaultMaxEntries || v.bytes+len(found) > vaultMaxBytes {
		return "[REDACTED:" + name + "]"
	}
	token := ""
	for token == "" || v.reserved[token] {
		v.next[label]++
		if v.next[label] > 999999 {
			return "[REDACTED:" + name + "]"
		}
		token = "[" + label + "_" + strconv.Itoa(v.next[label]) + "]"
	}
	v.values[token], v.issued[key] = found, token
	v.bytes += len(found)
	v.known = nil
	return token
}

// size is how many values the vault holds.
func (v *placeholderVault) size() int { return len(v.values) }

// holds reports whether token is a placeholder this request issued.
func (v *placeholderVault) holds(token string) bool {
	_, ok := v.values[token]
	return ok
}

// replace puts the value of every placeholder of text back. escaped writes
// each value as the inside of a JSON string, for text that is a piece of a
// JSON document; count adds to the answer's counters.
func (v *placeholderVault) replace(text string, escaped, count bool) string {
	at := strings.IndexByte(text, '[')
	if at < 0 || len(v.values) == 0 {
		return text
	}
	var out strings.Builder
	last := 0
	for at >= 0 {
		step := 1
		if end := placeholderEnd(text, at); end > 0 {
			step = end - at
			if value, ok := v.values[text[at:end]]; ok {
				out.WriteString(text[last:at])
				if escaped {
					quoted := quoteJSONText(value)
					out.Write(quoted[1 : len(quoted)-1])
				} else {
					out.WriteString(value)
				}
				last = end
				if count {
					v.restored++
				}
			} else if count {
				v.unrecognized++
			}
		}
		next := strings.IndexByte(text[at+step:], '[')
		if next < 0 {
			break
		}
		at += step + next
	}
	if last == 0 {
		return text
	}
	out.WriteString(text[last:])
	return out.String()
}

// answerText restores one text of an answer. A text that is itself a JSON
// document (a structured output, a tool's arguments) gets each value inside
// its strings, escaped, so the document stays valid.
func (v *placeholderVault) answerText(text string) string {
	if !strings.Contains(text, "[") {
		return text
	}
	if trimmed := strings.TrimSpace(text); len(trimmed) > 1 && (trimmed[0] == '{' || trimmed[0] == '[') {
		out, ok := rewriteJSONText([]byte(text), func(s string, kind toolArgToken) string {
			if kind != toolArgString {
				return s
			}
			return v.replace(s, false, true)
		})
		if ok {
			return string(out)
		}
	}
	return v.replace(text, false, true)
}

// partial returns the end of text that may be the beginning of one of this
// request's placeholders, cut by the end of a stream event, or "".
func (v *placeholderVault) partial(text string) string {
	at := strings.LastIndexByte(text, '[')
	if at < 0 || len(text)-at >= placeholderMaxBytes {
		return ""
	}
	tail := text[at:]
	for token := range v.values {
		if len(tail) < len(token) && strings.HasPrefix(token, tail) {
			return tail
		}
	}
	return ""
}

// maskKnown writes the placeholder of every value the vault holds where it
// stands as a whole word in text. The input stage uses it on the arguments
// of the assistant's earlier tool calls, where the gateway itself put the
// values back: they leave again as the placeholders they came from, whether
// or not a detector reads that argument the same way a second time.
func (v *placeholderVault) maskKnown(text string) string {
	if len(v.values) == 0 || text == "" {
		return text
	}
	if v.known == nil {
		v.knownToken = map[string]string{}
		for token, value := range v.values {
			// One value may sit under two labels: the first placeholder, in
			// order, names it here.
			if other, ok := v.knownToken[value]; !ok || token < other {
				v.knownToken[value] = token
			}
		}
		for value := range v.knownToken {
			v.known = append(v.known, value)
		}
		sort.Slice(v.known, func(i, j int) bool {
			if len(v.known[i]) != len(v.known[j]) {
				return len(v.known[i]) > len(v.known[j])
			}
			return v.known[i] < v.known[j]
		})
	}
	for _, value := range v.known {
		if !strings.Contains(text, value) {
			continue
		}
		token := v.knownToken[value]
		var out strings.Builder
		last := 0
		for from := 0; ; {
			i := strings.Index(text[from:], value)
			if i < 0 {
				break
			}
			start, end := from+i, from+i+len(value)
			from = end
			before, _ := utf8.DecodeLastRuneInString(text[:start])
			after, _ := utf8.DecodeRuneInString(text[end:])
			if wordRune(before) || wordRune(after) || insidePlaceholder(text, start) {
				continue
			}
			out.WriteString(text[last:start])
			out.WriteString(token)
			last = end
		}
		if last > 0 {
			out.WriteString(text[last:])
			text = out.String()
		}
	}
	return text
}

// insidePlaceholder reports whether text[at] lies inside a placeholder: a
// value found there is part of the placeholder's own name or number.
func insidePlaceholder(text string, at int) bool {
	open := strings.LastIndexByte(text[:at], '[')
	return open >= 0 && placeholderEnd(text, open) > at
}

// wordRune reports whether r continues a word: a value next to one is part
// of a longer text, not the value itself.
func wordRune(r rune) bool {
	return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

// railScan runs one guardrail over text. A reversible mask of a request
// with a vault writes placeholders; every other scan writes
// [REDACTED:<name>].
func railScan(rail config.Guardrail, text string, v *placeholderVault) (string, map[string]int) {
	if v != nil && rail.Reversible && !rail.Monitor() {
		return rail.ScanWith(text, v.placeholder)
	}
	return rail.Scan(text)
}

// restoredDialect is the API whose answers the gateway can restore, by the
// route the client called: the answer leaves in that route's shape whatever
// pipeline served it. Empty for every other route.
func restoredDialect(r *http.Request) string {
	if r.Method != http.MethodPost {
		return ""
	}
	switch r.URL.Path {
	case "/v1/chat/completions":
		return "chat"
	case "/v1/messages":
		return "messages"
	case "/v1/responses":
		return "responses"
	}
	return ""
}

// requestVault returns the vault the request's answer is restored from, if
// it has one.
func requestVault(r *http.Request) *placeholderVault {
	if u := usageFor(r); u != nil && u.answer != nil {
		if restore := u.answer.restorer(); restore != nil {
			return restore.vault
		}
	}
	return nil
}

// reversibleVault returns the vault a request's reversible masks write to,
// or nil when their findings are masked for good instead: the flag is off,
// the answer is not one the gateway restores (another route, a call the
// gateway makes to itself, whose answer it would read restored), or the
// conversation is kept by the provider. A stored conversation holds the
// placeholders of earlier requests, numbered by vaults that no longer
// exist: the same placeholder would stand for two values, and the gateway
// could put the wrong one back.
func (s *Server) reversibleVault(r *http.Request, c *config.Config, capability string, body map[string]json.RawMessage) *placeholderVault {
	if !c.Features[config.ReversibleMaskFlag] {
		return nil
	}
	u := usageFor(r)
	if u == nil || u.answer == nil || u.internalOrigin || isInternalCall(r) || restoredDialect(r) == "" {
		return nil
	}
	switch capability {
	case "chat", "messages":
	case "responses":
		// An item named by its ID is loaded from the provider's store like
		// a previous response.
		if responseFieldPresent(body["previous_response_id"]) || responseFieldPresent(body["conversation"]) || jsonTrue(body["background"]) || inputNamesItemReference(body["input"]) {
			return nil
		}
	default:
		return nil
	}
	// A request the input stage reads twice (a fallback to another alias)
	// keeps the vault its first pass filled.
	vault := requestVault(r)
	if vault == nil {
		vault = newPlaceholderVault()
	}
	if !vault.reserve(body) {
		return nil
	}
	return vault
}

// reversibleAmong reports whether any of the guardrails is a reversible
// mask.
func reversibleAmong(lists ...[]config.Guardrail) bool {
	for _, rails := range lists {
		for _, g := range rails {
			if g.Reversible && !g.Monitor() {
				return true
			}
		}
	}
	return false
}

// maskKnownInput passes every text the input stage reads, and the
// assistant's earlier tool calls, through maskKnown, on the request as the
// guardrails left it. A detector need not find a value twice: a name the
// analyzer read in one sentence and missed in another, or one the gateway
// itself put back into an earlier answer or tool call, leaves as the
// placeholder it already has.
func maskKnownInput(capability string, body, rewritten map[string]json.RawMessage, scan *guardScan) {
	current := make(map[string]json.RawMessage, len(body))
	for k, raw := range body {
		current[k] = raw
	}
	for k, raw := range rewritten {
		current[k] = raw
	}
	known := &guardScan{total: map[string]int{}, rewrite: scan.vault.maskKnown}
	if out, ok := walkGuardedInput(capability, current, known); ok && known.changed {
		for k, raw := range out {
			rewritten[k] = raw
		}
	}
	t := &toolArgScan{rewrite: scan.vault.maskKnown}
	t.history(capability, rewritten)
	scan.changed = scan.changed || known.changed || t.changed
}

// restoreAnswer puts the request's values back into a whole answer of the
// dialect: its visible text and the arguments of its tool calls, the fields
// the output guardrails mask. An answer of another shape (an error, a body
// that is not the route's) goes out as it is.
func (v *placeholderVault) restoreAnswer(dialect string, body []byte) []byte {
	if !bytes.Contains(body, []byte("[")) {
		return body
	}
	out, _, _, ok := scanAnswerWith(&guardScan{total: map[string]int{}, rewrite: v.answerText}, dialect, body)
	if !ok {
		return body
	}
	restore := func(s string) string { return v.replace(s, false, true) }
	if next, parsed := scanAnswerToolCalls(&toolArgScan{rewrite: restore}, dialect, out); parsed {
		out = next
	}
	return out
}
