package gateway

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// wsFrame builds one frame; mask=true masks it like a client frame.
func wsFrame(fin bool, opcode byte, payload []byte, mask ...bool) []byte {
	var b bytes.Buffer
	first := opcode
	if fin {
		first |= 0x80
	}
	b.WriteByte(first)
	bit := byte(0)
	if len(mask) > 0 && mask[0] {
		bit = 0x80
	}
	switch n := len(payload); {
	case n < 126:
		b.WriteByte(bit | byte(n))
	case n <= 0xffff:
		b.WriteByte(bit | 126)
		binary.Write(&b, binary.BigEndian, uint16(n))
	default:
		b.WriteByte(bit | 127)
		binary.Write(&b, binary.BigEndian, uint64(n))
	}
	if bit == 0 {
		b.Write(payload)
		return b.Bytes()
	}
	key := []byte{1, 2, 3, 4}
	b.Write(key)
	for i, c := range payload {
		b.WriteByte(c ^ key[i%4])
	}
	return b.Bytes()
}

// chunkReader hands out at most n bytes per Read, to prove the reader does
// not depend on how the stream is cut.
type chunkReader struct {
	data []byte
	n    int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	k := min(c.n, len(p), len(c.data))
	copy(p, c.data[:k])
	c.data = c.data[k:]
	return k, nil
}

func readAll(t *testing.T, data []byte, chunk int, masked bool) ([]wsMessage, error) {
	t.Helper()
	r := newWSReader(bufio.NewReaderSize(&chunkReader{data: data, n: chunk}, 16), masked)
	var out []wsMessage
	for {
		m, err := r.next()
		if err != nil {
			return out, err
		}
		out = append(out, m)
	}
}

// Fragmented messages are reassembled whole, a control frame between their
// fragments comes out first, and the raw bytes are exactly what arrived, in
// either direction and with any chunking.
func TestRealtimeFrameReaderAssemblesFragmentsAroundControlFrames(t *testing.T) {
	for _, masked := range []bool{false, true} {
		msg := []byte(`{"type":"response.done","response":{"id":"r1"}}`)
		var stream bytes.Buffer
		stream.Write(wsFrame(true, wsOpText, []byte(`{"type":"session.created"}`), masked))
		stream.Write(wsFrame(true, wsOpBinary, bytes.Repeat([]byte{7}, 70000), masked)) // 64-bit length
		first := wsFrame(false, wsOpText, msg[:20], masked)
		ping := wsFrame(true, wsOpPing, []byte("ping"), masked)
		rest := wsFrame(true, wsOpContinuation, msg[20:], masked)
		stream.Write(first)
		stream.Write(ping)
		stream.Write(rest)
		for _, chunk := range []int{1, 3, 4096, stream.Len()} {
			got, err := readAll(t, stream.Bytes(), chunk, masked)
			if !errors.Is(err, io.EOF) || len(got) != 4 {
				t.Fatalf("masked=%v chunk %d: %d messages, %v", masked, chunk, len(got), err)
			}
			if got[1].opcode != wsOpBinary || len(got[1].payload) != 70000 || got[1].payload[0] != 7 {
				t.Fatalf("binary message %d bytes", len(got[1].payload))
			}
			if !got[2].control() || string(got[2].payload) != "ping" || !bytes.Equal(got[2].raw, ping) {
				t.Fatalf("control frame between fragments: %+v", got[2])
			}
			if got[3].opcode != wsOpText || !bytes.Equal(got[3].payload, msg) || !bytes.Equal(got[3].raw, append(append([]byte{}, first...), rest...)) {
				t.Fatalf("reassembled message: %q", got[3].payload)
			}
		}
	}
}

// Every frame the reader cannot follow is a protocol error, never a panic
// or a silently skipped message, and the bytes read so far are handed back.
func TestRealtimeFrameReaderRejectsWhatItCannotFollow(t *testing.T) {
	text := []byte(`{"type":"x"}`)
	compressed := wsFrame(true, wsOpText, text)
	compressed[0] |= 0x40
	for name, tc := range map[string]struct {
		data   []byte
		masked bool
	}{
		"compressed":             {compressed, false},
		"masked server frame":    {wsFrame(true, wsOpText, text, true), false},
		"unmasked client frame":  {wsFrame(true, wsOpText, text), true},
		"unknown opcode":         {wsFrame(true, 0x3, text), false},
		"fragmented control":     {wsFrame(false, wsOpPing, []byte("x")), false},
		"oversized control":      {wsFrame(true, wsOpPing, bytes.Repeat([]byte("x"), 126)), false},
		"orphan continuation":    {wsFrame(true, wsOpContinuation, text), false},
		"message inside message": {append(wsFrame(false, wsOpText, text), wsFrame(true, wsOpText, text)...), false},
		"64-bit length msb":      {[]byte{0x81, 127, 0x80, 0, 0, 0, 0, 0, 0, 1, 'x'}, false},
	} {
		got, err := readAll(t, tc.data, 5, tc.masked)
		if !errors.Is(err, errWSProtocol) || len(got) != 0 {
			t.Errorf("%s: %d messages, %v", name, len(got), err)
		}
	}
	r := newWSReader(bufio.NewReader(bytes.NewReader(append(wsFrame(false, wsOpText, text), compressed...))), false)
	if _, err := r.next(); !errors.Is(err, errWSProtocol) {
		t.Fatal(err)
	}
	if want := append(wsFrame(false, wsOpText, text), compressed[:2]...); !bytes.Equal(r.unforwarded(), want) {
		t.Fatalf("unforwarded %q want %q", r.unforwarded(), want)
	}
}

// A message above the limit stops at its header: the payload is never
// buffered.
func TestRealtimeFrameReaderBoundsMessageSize(t *testing.T) {
	r := newWSReader(bufio.NewReader(bytes.NewReader(append(wsFrame(false, wsOpText, bytes.Repeat([]byte("a"), 60)), wsFrame(true, wsOpContinuation, bytes.Repeat([]byte("a"), 60))...))), false)
	r.limit = 100
	if _, err := r.next(); !errors.Is(err, errWSTooLarge) {
		t.Fatal(err)
	}
	if n := len(r.unforwarded()); n != 62+2 {
		t.Fatalf("unforwarded %d bytes", n)
	}
}

// Frames the gateway builds round-trip through the reader, masked toward
// the provider and unmasked toward the client.
func TestRealtimeFrameEncodeRoundTrip(t *testing.T) {
	for _, size := range []int{0, 125, 126, 65535, 65536} {
		payload := bytes.Repeat([]byte("z"), size)
		for _, mask := range []bool{false, true} {
			got, err := readAll(t, wsEncode(wsOpText, payload, mask), 7, mask)
			if !errors.Is(err, io.EOF) || len(got) != 1 || !bytes.Equal(got[0].payload, payload) {
				t.Fatalf("size %d mask %v: %v", size, mask, err)
			}
		}
	}
	if p := wsClosePayload(1001, strings.Repeat("r", 200)); len(p) != 125 || binary.BigEndian.Uint16(p) != 1001 {
		t.Fatalf("close payload %d", len(p))
	}
}

func TestRealtimeUsageParsing(t *testing.T) {
	rate := &config.QuotaRate{InputUSDPerMillion: "4", OutputUSDPerMillion: "16", AudioInputUSDPerMillion: "32", AudioOutputUSDPerMillion: "64"}
	for name, tc := range map[string]struct {
		raw       string
		rate      *config.QuotaRate
		ok        bool
		split     config.QuotaRealtimeTokens
		cached    int64
		priceable bool
	}{
		"split":           {`{"total_tokens":180,"input_tokens":100,"output_tokens":80,"input_token_details":{"cached_tokens":40,"text_tokens":30,"audio_tokens":70},"output_token_details":{"text_tokens":20,"audio_tokens":60}}`, rate, true, config.QuotaRealtimeTokens{TextInput: 30, AudioInput: 70, TextOutput: 20, AudioOutput: 60}, 40, true},
		"no split":        {`{"input_tokens":10,"output_tokens":5}`, rate, true, config.QuotaRealtimeTokens{AudioInput: 10, AudioOutput: 5}, -1, true},
		"image input":     {`{"input_tokens":10,"output_tokens":0,"input_token_details":{"text_tokens":5,"audio_tokens":0,"image_tokens":5}}`, rate, true, config.QuotaRealtimeTokens{TextInput: 5}, -1, false},
		"total mismatch":  {`{"total_tokens":9,"input_tokens":10,"output_tokens":5}`, rate, false, config.QuotaRealtimeTokens{}, -1, false},
		"split mismatch":  {`{"input_tokens":10,"output_tokens":5,"input_token_details":{"text_tokens":1,"audio_tokens":1}}`, rate, false, config.QuotaRealtimeTokens{}, -1, false},
		"cached too many": {`{"input_tokens":10,"output_tokens":5,"input_token_details":{"cached_tokens":11}}`, rate, false, config.QuotaRealtimeTokens{}, -1, false},
		"negative":        {`{"input_tokens":-1,"output_tokens":5}`, rate, false, config.QuotaRealtimeTokens{}, -1, false},
		"missing output":  {`{"input_tokens":1}`, rate, false, config.QuotaRealtimeTokens{}, -1, false},
		"null":            {`null`, rate, false, config.QuotaRealtimeTokens{}, -1, false},
		"not an object":   {`"x"`, rate, false, config.QuotaRealtimeTokens{}, -1, false},
	} {
		u, ok := parseRealtimeUsage(json.RawMessage(tc.raw), tc.rate)
		if ok != tc.ok {
			t.Errorf("%s: ok=%v", name, ok)
			continue
		}
		if !ok {
			continue
		}
		if u.split != tc.split || u.priceable != tc.priceable || (tc.cached >= 0) != (u.cached != nil) || (u.cached != nil && *u.cached != tc.cached) {
			t.Errorf("%s: %+v", name, u)
		}
	}
	// With text priced above audio (unusual), an unsplit count takes the
	// text side, still the higher price.
	u, ok := parseRealtimeUsage(json.RawMessage(`{"input_tokens":10,"output_tokens":5}`), &config.QuotaRate{InputUSDPerMillion: "9", OutputUSDPerMillion: "9", AudioInputUSDPerMillion: "1", AudioOutputUSDPerMillion: "1"})
	if !ok || u.split != (config.QuotaRealtimeTokens{TextInput: 10, TextOutput: 5}) {
		t.Fatalf("%+v", u)
	}
}

// The reservation estimate converts appended audio by its format, counts
// the conversation billed again on each response, and resolves "inf" to
// the configured default.
func TestRealtimeEstimate(t *testing.T) {
	rs := &rtSession{cfg: &config.Config{}, audioBytesPerSecond: realtimeDefaultAudioBytesPerSecond}
	in, out := rs.estimate(nil, false)
	if in != realtimeInputOverhead || out != config.DefaultRealtimeMaxOutputTokens {
		t.Fatal(in, out)
	}
	// One second of pcm16 at 24 kHz, base64.
	rs.addAudio(64000)
	if in, _ = rs.estimate(nil, false); in != realtimeInputOverhead+realtimeAudioTokensPerSecond {
		t.Fatal(in)
	}
	// The same bytes in G.711 are six seconds.
	rs.applySession(json.RawMessage(`{"input_audio_format":"g711_ulaw"}`), false)
	rs.addAudio(64000)
	if in, _ = rs.estimate(nil, false); in != realtimeInputOverhead+7*realtimeAudioTokensPerSecond {
		t.Fatal(in)
	}
	// A client asking for a smaller limit waits for the provider; a larger
	// one applies at once.
	rs.applySession(json.RawMessage(`{"max_response_output_tokens":100}`), false)
	if _, out = rs.estimate(nil, false); out != config.DefaultRealtimeMaxOutputTokens {
		t.Fatal(out)
	}
	rs.applySession(json.RawMessage(`{"max_output_tokens":100}`), true)
	if _, out = rs.estimate(nil, false); out != 100 {
		t.Fatal(out)
	}
	rs.applySession(json.RawMessage(`{"audio":{"input":{"format":{"type":"audio/pcm","rate":24000}}},"max_output_tokens":"inf"}`), true)
	if _, out = rs.estimate(nil, false); out != config.DefaultRealtimeMaxOutputTokens || rs.audioBytesPerSecond != realtimeDefaultAudioBytesPerSecond {
		t.Fatal(out, rs.audioBytesPerSecond)
	}
	override := int64(50)
	if _, out = rs.estimate(&override, true); out != 50 {
		t.Fatal(out)
	}
	rs.prevInput, rs.prevOutput, rs.doneMark = 1000, 300, rs.newInput
	rs.addText(10)
	if in, _ = rs.estimate(nil, false); in != 1000+300+10+realtimeInputOverhead {
		t.Fatal(in)
	}
	// An audio item counts by duration, the rest of the item by size.
	before := rs.newInput
	item := `{"type":"message","content":[{"type":"input_audio","audio":"` + strings.Repeat("A", 64000) + `"}]}`
	rs.addItem(json.RawMessage(item))
	if got := rs.newInput - before; got != realtimeAudioTokensPerSecond+int64(len(item)-64000) {
		t.Fatal(got)
	}
	rs.cfg.Realtime.DefaultMaxOutputTokens = 777
	if _, out = rs.estimate(nil, false); out != 777 {
		t.Fatal(out)
	}
}
