package realcall

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// recordingFormat is the version of the recording files.
const recordingFormat = 1

// cassette is one test's recording: its calls in the order they were made.
type cassette struct {
	Format       int           `json:"format"`
	Test         string        `json:"test"`
	Covers       []string      `json:"covers,omitempty"`
	Interactions []interaction `json:"interactions"`
}

type interaction struct {
	// Key is the SHA-256 of the canonical request; Request is that request,
	// one line per element, so a drift is shown as a line diff.
	Key      string   `json:"request_sha256"`
	Request  []string `json:"request"`
	Response answer   `json:"response"`
}

type answer struct {
	Status     int                 `json:"status"`
	Header     map[string][]string `json:"header,omitempty"`
	Body       string              `json:"body,omitempty"`
	BodyBase64 string              `json:"body_base64,omitempty"`
}

// The request headers that are part of a request's identity and the
// response headers that are kept. Every other header (credentials, request
// IDs, dates, cookies, organization and project names) is dropped.
var (
	requestHeaders  = []string{"Content-Type", "Anthropic-Version", "Anthropic-Beta", "Openai-Beta"}
	responseHeaders = []string{"Content-Type", "Content-Encoding", "X-Gemini-Service-Tier"}
)

// secretQuery are query parameters that carry a credential or a signature.
var secretQuery = map[string]bool{"key": true, "api_key": true, "apikey": true, "access_token": true, "x-amz-signature": true, "x-amz-credential": true, "x-amz-security-token": true, "sig": true}

// longValue is the length past which a JSON string of a request is kept as
// its hash: an encoded image or document still keys the request exactly
// without filling the recording.
const longValue = 512

var unsafeName = lazyregexp.New(`[^A-Za-z0-9_.-]`)

func recordingPath(test string) string {
	name := unsafeName.ReplaceAllString(strings.ReplaceAll(test, "/", "__"), "_")
	return filepath.Join("testdata", "recordings", name+".json")
}

func readCassette(path string) (*cassette, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- recordingPath: the sanitized test name under testdata/recordings
	if err != nil {
		return nil, fmt.Errorf("no recording at %s", path)
	}
	var c cassette
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil || c.Format != recordingFormat || len(c.Interactions) == 0 {
		return nil, fmt.Errorf("recording %s is unreadable or empty", path)
	}
	return &c, nil
}

// scrubURL drops credentials from a URL and orders its query.
func scrubURL(u *url.URL) string {
	c := *u
	c.User = nil
	q := c.Query()
	for name := range q {
		if secretQuery[strings.ToLower(name)] {
			q.Del(name)
		}
	}
	c.RawQuery = q.Encode()
	c.Fragment = ""
	return c.String()
}

// canonical is a request as the recording keys it: method, URL without
// credentials, the identity headers and the body in a stable form (JSON with
// sorted members, multipart by part, long values hashed).
func canonical(method, rawURL string, header http.Header, body []byte) []string {
	lines := []string{method + " " + rawURL}
	for _, name := range requestHeaders {
		value := header.Get(name)
		if value == "" {
			continue
		}
		if name == "Content-Type" {
			if media, _, err := mime.ParseMediaType(value); err == nil {
				value = media
			}
		}
		lines = append(lines, strings.ToLower(name)+": "+value)
	}
	if len(body) == 0 {
		return lines
	}
	lines = append(lines, "")
	return append(lines, canonicalBody(header.Get("Content-Type"), body)...)
}

func canonicalBody(contentType string, body []byte) []string {
	media, params, _ := mime.ParseMediaType(contentType)
	switch {
	case strings.HasPrefix(media, "multipart/") && params["boundary"] != "":
		if lines, ok := canonicalMultipart(body, params["boundary"]); ok {
			return lines
		}
	case media == "application/x-www-form-urlencoded":
		if form, err := url.ParseQuery(string(body)); err == nil {
			for name := range form {
				if secretQuery[strings.ToLower(name)] || strings.Contains(strings.ToLower(name), "secret") {
					form.Set(name, "[credential]")
				}
			}
			return strings.Split(form.Encode(), "&")
		}
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if dec.Decode(&doc) == nil && !dec.More() {
		out, _ := json.MarshalIndent(shorten(doc), "", "  ")
		return strings.Split(string(out), "\n")
	}
	if utf8.Valid(body) && !bytes.ContainsRune(body, 0) {
		return strings.Split(string(body), "\n")
	}
	return []string{digest(body)}
}

func canonicalMultipart(body []byte, boundary string) ([]string, bool) {
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	var lines []string
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return lines, true
		}
		if err != nil {
			return nil, false
		}
		content, err := io.ReadAll(part)
		if err != nil {
			return nil, false
		}
		lines = append(lines, fmt.Sprintf("part name=%q filename=%q type=%q", part.FormName(), part.FileName(), part.Header.Get("Content-Type")))
		if utf8.Valid(content) && len(content) <= longValue {
			lines = append(lines, strings.Split(string(content), "\n")...)
		} else {
			lines = append(lines, digest(content))
		}
	}
}

// shorten replaces long JSON strings with their hash.
func shorten(v any) any {
	switch value := v.(type) {
	case map[string]any:
		for k, member := range value {
			value[k] = shorten(member)
		}
	case []any:
		for i, member := range value {
			value[i] = shorten(member)
		}
	case string:
		if len(value) > longValue {
			return digest([]byte(value))
		}
	}
	return v
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return fmt.Sprintf("sha256:%s bytes:%d", hex.EncodeToString(sum[:]), len(b))
}

func requestKey(lines []string) string {
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// recordBook keeps a live run's calls until the test ends.
type recordBook struct {
	mu    sync.Mutex
	calls []liveCall
}

type liveCall struct {
	method, url string
	header      http.Header
	body        []byte
	status      int
	respHeader  http.Header
	answer      *teeBody
}

func (b *recordBook) add(req *http.Request, body []byte, resp *http.Response, answer *teeBody) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, liveCall{method: req.Method, url: scrubURL(req.URL), header: req.Header.Clone(), body: body, status: resp.StatusCode, respHeader: resp.Header.Clone(), answer: answer})
}

// Volatile identifiers a provider mints per call: prefixed IDs anywhere, and
// the values of members that name a request, a response or a deployment
// fingerprint. Each is replaced, wherever it appears in the recording
// (a later request may send it back), by a stable stand-in.
var (
	prefixedID   = lazyregexp.New(`\b((?:chatcmpl|cmpl|msg|msgbatch|resp|req|rs|fc|call|toolu|srvtoolu|batch|file|gen|run|evt|ws|img|ig)[-_])([A-Za-z0-9]{12,})\b`)
	volatileJSON = lazyregexp.New(`"(responseId|response_id|request_id|requestId|system_fingerprint|id|voice_id)"\s*:\s*"([A-Za-z0-9_-]{6,})"`)
)

// generated tells a minted identifier from a name: mixed case and a digit
// (model names are lower case).
func generated(v string) bool {
	return strings.ContainsAny(v, "0123456789") && strings.ToLower(v) != v && strings.ToUpper(v) != v
}

type scrubber struct {
	secrets []string
	ids     map[string]string
	order   int
}

func (s *scrubber) collect(text string) {
	for _, m := range prefixedID.FindAllStringSubmatch(text, -1) {
		if strings.ContainsAny(m[2], "0123456789") {
			s.mint(m[0], m[1])
		}
	}
	for _, m := range volatileJSON.FindAllStringSubmatch(text, -1) {
		if m[1] != "id" && m[1] != "voice_id" || len(m[2]) >= 16 && generated(m[2]) {
			s.mint(m[2], "")
		}
	}
}

func (s *scrubber) mint(value, prefix string) {
	if _, ok := s.ids[value]; ok || strings.Contains(value, "recorded") {
		return
	}
	s.order++
	s.ids[value] = fmt.Sprintf("%srecorded%04d", prefix, s.order)
}

func (s *scrubber) apply(text string) string {
	for _, secret := range s.secrets {
		text = strings.ReplaceAll(text, secret, "[credential]")
	}
	// Longest first, so an ID never replaces part of a longer one.
	values := make([]string, 0, len(s.ids))
	for v := range s.ids {
		values = append(values, v)
	}
	sort.Slice(values, func(i, j int) bool {
		return len(values[i]) > len(values[j]) || len(values[i]) == len(values[j]) && values[i] < values[j]
	})
	for _, v := range values {
		text = strings.ReplaceAll(text, v, s.ids[v])
	}
	return text
}

// build turns the live calls into a recording with credentials and
// volatile identifiers scrubbed.
func (b *recordBook) build(test string, covers, secrets []string) (*cassette, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.calls) == 0 {
		return nil, errors.New("the test made no provider call to record")
	}
	s := &scrubber{secrets: secrets, ids: map[string]string{}}
	answers := make([][]byte, len(b.calls))
	for i, call := range b.calls {
		answers[i] = call.answer.bytes()
		if utf8.Valid(answers[i]) {
			s.collect(string(answers[i]))
		}
	}
	c := &cassette{Format: recordingFormat, Test: test, Covers: covers}
	for i, call := range b.calls {
		body := call.body
		if utf8.Valid(body) {
			body = []byte(s.apply(string(body)))
		}
		lines := canonical(call.method, s.apply(call.url), call.header, body)
		a := answer{Status: call.status, Header: map[string][]string{}}
		for _, name := range responseHeaders {
			for _, v := range call.respHeader.Values(name) {
				a.Header[name] = append(a.Header[name], s.apply(v))
			}
		}
		if utf8.Valid(answers[i]) && !bytes.ContainsRune(answers[i], 0) {
			a.Body = s.apply(string(answers[i]))
		} else {
			a.BodyBase64 = base64.StdEncoding.EncodeToString(answers[i])
		}
		c.Interactions = append(c.Interactions, interaction{Key: requestKey(lines), Request: lines, Response: a})
	}
	out, _ := json.Marshal(c)
	for _, secret := range secrets {
		if strings.Contains(string(out), secret) || strings.Contains(string(out), base64.StdEncoding.EncodeToString([]byte(secret))) {
			return nil, errors.New("a credential survived scrubbing")
		}
	}
	return c, nil
}

// saveRecording writes the recording of a live run that passed.
func (s *Session) saveRecording() {
	if s.t.Failed() {
		s.t.Logf("realcall: the recording was not rewritten: the test failed")
		return
	}
	s.mu.Lock()
	secrets := append([]string(nil), s.secrets...)
	s.mu.Unlock()
	c, err := s.book.build(s.t.Name(), s.plan.Covers, secrets)
	if err != nil {
		s.t.Errorf("realcall: recording not written: %v", err)
		return
	}
	out, _ := json.MarshalIndent(c, "", "  ")
	path := recordingPath(s.t.Name())
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- testdata/recordings, versioned in the repository
		s.t.Errorf("realcall: recording not written: %v", err)
		return
	}
	if err := os.WriteFile(path, append(out, '\n'), 0o644); err != nil { // #nosec G306 -- a versioned test fixture with every secret scrubbed (book.build)
		s.t.Errorf("realcall: recording not written: %v", err)
		return
	}
	s.t.Logf("realcall: recorded %d calls in %s", len(c.Interactions), path)
}

// replay answers req from the recording, or fails the test with the closest
// recorded request and a diff.
func (s *Session) replay(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = readAll(req.Body); err != nil {
			return nil, err
		}
	}
	lines := canonical(req.Method, scrubURL(req.URL), req.Header, body)
	key := requestKey(lines)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, in := range s.tape.Interactions {
		if s.used[i] || in.Key != key {
			continue
		}
		s.used[i] = true
		return in.Response.httpResponse(req)
	}
	closest, best := -1, 0
	for i, in := range s.tape.Interactions {
		if d := distance(in.Request, lines); closest < 0 || d < best || d == best && s.used[closest] && !s.used[i] {
			closest, best = i, d
		}
	}
	state := "unused"
	if s.used[closest] {
		state = "already replayed"
	}
	s.t.Errorf("realcall: %s %s drifted from the recording %s; the closest recorded request (#%d, %s) differs by:\n%s\nre-record with scripts/record-provider-calls.py if the change is intended",
		req.Method, scrubURL(req.URL), recordingPath(s.t.Name()), closest+1, state, diff(s.tape.Interactions[closest].Request, lines))
	return nil, errNotFound
}

func (a answer) httpResponse(req *http.Request) (*http.Response, error) {
	body := []byte(a.Body)
	if a.BodyBase64 != "" {
		var err error
		if body, err = base64.StdEncoding.DecodeString(a.BodyBase64); err != nil {
			return nil, errors.New("realcall: recorded body unreadable")
		}
	}
	header := http.Header{}
	for name, values := range a.Header {
		header[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
	}
	return &http.Response{Status: fmt.Sprintf("%d %s", a.Status, http.StatusText(a.Status)), StatusCode: a.Status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: header, Body: newBody(body), ContentLength: int64(len(body)), Request: req}, nil
}

// checkUnused fails the test when a recorded call was not made: the
// recording is stale.
func (s *Session) checkUnused() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var missing []string
	for i, in := range s.tape.Interactions {
		if !s.used[i] {
			missing = append(missing, fmt.Sprintf("#%d %s", i+1, in.Request[0]))
		}
	}
	if len(missing) > 0 {
		s.t.Errorf("realcall: %d recorded calls of %s were not made (a stale recording; re-record with scripts/record-provider-calls.py): %s", len(missing), recordingPath(s.t.Name()), strings.Join(missing, "; "))
	}
}

// distance is the number of lines one request has that the other lacks.
func distance(a, b []string) int {
	return len(a) + len(b) - 2*lcs(a, b)
}

func lcs(a, b []string) int {
	prev, cur := make([]int, len(b)+1), make([]int, len(b)+1)
	for i := range a {
		for j := range b {
			if a[i] == b[j] {
				cur[j+1] = prev[j] + 1
			} else {
				cur[j+1] = max(cur[j], prev[j+1])
			}
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// diff prints the lines of the recorded request (-) and of the request made
// (+) that differ, at most 40 of them.
func diff(recorded, made []string) string {
	n, m := len(recorded), len(made)
	table := make([][]int, n+1)
	for i := range table {
		table[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if recorded[i] == made[j] {
				table[i][j] = table[i+1][j+1] + 1
			} else {
				table[i][j] = max(table[i+1][j], table[i][j+1])
			}
		}
	}
	var out []string
	i, j := 0, 0
	for (i < n || j < m) && len(out) < 40 {
		switch {
		case i < n && j < m && recorded[i] == made[j]:
			i, j = i+1, j+1
		case j < m && (i == n || table[i][j+1] >= table[i+1][j]):
			out = append(out, "+ "+made[j])
			j++
		default:
			out = append(out, "- "+recorded[i])
			i++
		}
	}
	return strings.Join(out, "\n")
}

func readAll(r io.ReadCloser) ([]byte, error) {
	defer r.Close()
	return io.ReadAll(r)
}

func newBody(b []byte) io.ReadCloser { return io.NopCloser(bytes.NewReader(b)) }
