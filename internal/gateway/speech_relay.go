package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Speech delivery. A speech clip is relayed as the provider sends it,
// with a flush per read: the request log holds a relayed body until 64 KiB
// or its first flush (statusWriter), which kept the first byte of a 3 s clip
// back for 2.4 s. A clip the provider cut is told to the client by aborting
// its connection, never by a normal end, and is recorded through the cut
// answer path (noteStreamCut). A client that hangs up ends the copy
// at its next write, the handler returns and the provider call is cancelled.

// errSpeechBufferExceeded is a clip longer than the alias buffers.
var errSpeechBufferExceeded = errors.New("speech clip exceeds the buffer limit of the alias")

type upstreamHeadersKey struct{}

// withUpstreamHeaders adds fixed request headers to the provider call made
// under ctx. The credential and the provider's own fixed headers are set
// after them and win.
func withUpstreamHeaders(ctx context.Context, h http.Header) context.Context {
	if len(h) == 0 {
		return ctx
	}
	return context.WithValue(ctx, upstreamHeadersKey{}, h)
}

// speechSource reads the provider's clip and reports its first byte: from
// there on a per-character provider has charged the whole request, whatever
// happens to the rest of the clip.
type speechSource struct {
	io.Reader
	first func()
	seen  bool
}

func (s *speechSource) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if n > 0 && !s.seen {
		s.seen = true
		if s.first != nil {
			s.first()
		}
	}
	return n, err
}

// relaySpeech sends a successful speech answer to the client. It returns
// the error that kept the clip from being delivered whole, and whether the
// client's connection must be aborted: part of the clip is already out and
// ending the response normally would make it look complete.
func (s *Server) relaySpeech(w http.ResponseWriter, r *http.Request, upstream *http.Response, m *config.Model, provider string) (abort bool, err error) {
	if s.current(r).Features["speech_buffer"] && m.BuffersSpeech() {
		// A buffered clip is answered whole with a success status, or as
		// an error: an error answer is not valued (non_success_response),
		// so nothing is marked charged here and a clip the provider cut
		// keeps an unknown cost, never a settled one without an amount.
		return false, s.relaySpeechWhole(w, r, upstream.Body, upstream.StatusCode, m.SpeechBufferBytes(), provider)
	}
	u := usageFor(r)
	src := &speechSource{Reader: upstream.Body, first: func() {
		// A request priced by its characters is charged in full by the
		// provider once the clip starts: the charge no longer depends on
		// the clip's end or on the client still being there. A token-priced
		// clip (Gemini) is charged by the usage its end reports, so a cut
		// one stays unknown.
		if u != nil && u.durable != nil && u.mediaUnits != nil {
			u.durable.markCharged()
		}
	}}
	// The first piece is read before the status goes out: a clip that
	// fails before any audio is answered as an error, not as a 200 that is
	// then aborted with nothing in it.
	pooled := copyBuffers.Get().(*[]byte)
	n, readErr := src.Read(*pooled)
	if n == 0 && readErr != nil && readErr != io.EOF {
		copyBuffers.Put(pooled)
		return false, s.speechFailedBeforeAudio(w, r, readErr, provider)
	}
	// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
	w.WriteHeader(upstream.StatusCode)
	c := copyStream(w, io.MultiReader(bytes.NewReader((*pooled)[:n]), src))
	copyBuffers.Put(pooled)
	if errors.Is(c.readErr, errGeminiSpeechRefused) {
		// The provider ended the clip for its content (a safety stop, the
		// output limit): not an outage of the destination, so it is not a
		// provider cut and takes no part in the circuit.
		noteStreamCut(r, "gateway")
		s.log.LogAttrs(r.Context(), slog.LevelWarn, "speech_clip_refused", slog.String("provider", provider), slog.Int64("bytes_sent", c.bytes), slog.String("error", upstreamCause(c.readErr)))
		return true, c.readErr
	}
	s.logStreamCopy(r, provider, c)
	switch {
	case c.writeErr != nil:
		return false, c.writeErr
	case c.readErr != nil:
		return true, c.readErr
	}
	return false, nil
}

// speechFailedBeforeAudio answers a clip that failed before its first byte:
// nothing is out yet, so the client gets an error status. The cut is
// recorded as for any other answer the provider started and did not finish.
func (s *Server) speechFailedBeforeAudio(w http.ResponseWriter, r *http.Request, err error, provider string) error {
	s.logStreamCopy(r, provider, streamCopy{readErr: err})
	if u := usageFor(r); u != nil && u.streamCut == "provider" {
		// gateway:problem-logged logStreamCopy stream_copy_failed already owns the provider's cut
		problem(w, http.StatusBadGateway, streamInterruptedCode, "The provider cut the clip before its first byte; nothing was delivered")
		return err
	}
	// gateway:problem-logged logStreamCopy stream_copy_failed already owns the cause
	writeUpstreamProblem(w, r.Context(), err)
	return err
}

// relaySpeechWhole is speech.delivery buffer: nothing reaches the client
// until the provider ended the clip, and a clip it cut, or one over the
// alias's limit, is answered as an error instead.
func (s *Server) relaySpeechWhole(w http.ResponseWriter, r *http.Request, src io.Reader, status int, limit int64, provider string) error {
	clip, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil {
		// Logs the cut once and records whose it was.
		s.logStreamCopy(r, provider, streamCopy{readErr: err})
		if u := usageFor(r); u != nil && u.streamCut == "provider" {
			// gateway:problem-logged logStreamCopy stream_copy_failed already owns the provider's cut
			problem(w, http.StatusBadGateway, streamInterruptedCode, "The provider cut the clip before its end; nothing was delivered")
			return err
		}
		// gateway:problem-logged logStreamCopy stream_copy_failed already owns the cause
		writeUpstreamProblem(w, r.Context(), err)
		return err
	}
	if int64(len(clip)) > limit {
		// The gateway gave the clip up: it was not relayed whole, and the
		// destination did nothing wrong.
		noteStreamCut(r, "gateway")
		s.fail(w, r, http.StatusBadGateway, "speech_buffer_exceeded", "The clip is longer than this alias buffers ("+mibText(limit)+"); raise speech.buffer_max_mib or use stream delivery", errSpeechBufferExceeded)
		return errSpeechBufferExceeded
	}
	finishWavHeader(clip)
	w.Header().Set("Content-Length", strconv.Itoa(len(clip)))
	// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
	w.WriteHeader(status)
	if _, err := w.Write(clip); err != nil {
		s.logStreamCopy(r, provider, streamCopy{writeErr: err})
		return err
	}
	return nil
}

// noteGeminiSpeech records the usage a Gemini clip reported at its end:
// the tokens the provider bills. A cut clip reported none and stays
// unknown, never zero.
func (u *usageState) noteGeminiSpeech(usage *geminiSpeechUsage, whole bool) {
	if !whole || usage.input == nil || usage.output == nil {
		if u.valuation != nil && u.valuation.reason == "" {
			u.valuation.reason = "provider_usage_unproven"
		}
		return
	}
	u.inputTokens, u.outputTokens = usage.input, usage.output
	if v := u.valuation; v != nil && v.reason == "" && v.rate != nil && !store.MediaUnits[v.rate.Unit] {
		v.tokens = &config.QuotaTokens{Input: *usage.input, Output: *usage.output}
	}
}

// finishWavHeader writes the real sizes into a streamed WAV header
// (wavStreamHeader) once the whole clip is in hand, as buffer delivery has it.
func finishWavHeader(clip []byte) {
	if len(clip) < 44 || !bytes.Equal(clip[:44], wavStreamHeader()) || int64(len(clip)) > 0xFFFFFFFF {
		return
	}
	binary.LittleEndian.PutUint32(clip[4:], uint32(len(clip)-8))   // #nosec G115 -- 44 <= len(clip) <= 0xFFFFFFFF, checked above
	binary.LittleEndian.PutUint32(clip[40:], uint32(len(clip)-44)) // #nosec G115 -- 44 <= len(clip) <= 0xFFFFFFFF, checked above
}
