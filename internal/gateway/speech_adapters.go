package gateway

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// The speech adapters: /v1/audio/speech in the OpenAI form becomes
// the provider's own request, and the provider's audio comes back as the
// route's answer. Each adapter has its own flag. A member of the OpenAI
// request the provider has no equivalent for is refused before the call
// (422 unsupported_on_provider), never dropped or approximated.

// speechPlan is one provider call of a speech adapter.
type speechPlan struct {
	path        string
	contentType string
	payload     []byte
	headers     http.Header
	// gemini is the client format of a Gemini clip (pcm or wav): its answer
	// is a stream of JSON events, decoded into the audio they carry.
	gemini string
}

// speechRequest is the OpenAI speech request every adapter reads.
type speechRequest struct {
	Input          string   `json:"input"`
	Voice          string   `json:"voice"`
	ResponseFormat string   `json:"response_format"`
	Speed          *float64 `json:"speed"`
	Instructions   string   `json:"instructions"`
}

func decodeSpeechRequest(fields map[string]json.RawMessage) (speechRequest, error) {
	body, _ := json.Marshal(fields)
	var in speechRequest
	if err := json.Unmarshal(body, &in); err != nil {
		return in, errors.New("speech request is not valid JSON")
	}
	return in, nil
}

// speechAdapter names the adapter that serves a speech call to p, and the
// flag that enables it; empty for the OpenAI-compatible pass-through and
// ElevenLabs, which predate the per-adapter flags.
func speechAdapter(p *config.Provider) (adapter, flag string) {
	switch {
	case p.Protocol == config.ProtocolPolly:
		return "polly", "speech_polly"
	case p.Protocol == config.ProtocolAzureSpeech:
		return "azure", "speech_azure"
	case p.Protocol == "gemini":
		return "gemini", "speech_gemini"
	}
	return "", ""
}

func planSpeech(adapter string, fields map[string]json.RawMessage, model string) (speechPlan, error) {
	switch adapter {
	case "polly":
		return planPollySpeech(fields, model)
	case "azure":
		return planAzureSpeech(fields)
	}
	return planGeminiSpeech(fields, model)
}

// Amazon Polly SynthesizeSpeech: POST /v1/speech, signed with SigV4. The
// target's model is the engine; the voice is a Polly voice ID.
// https://docs.aws.amazon.com/polly/latest/dg/API_SynthesizeSpeech.html

var pollyVoice = lazyregexp.New(`^[A-Za-z]{2,32}$`)

// pollyFormats maps OpenAI's response_format to Polly's OutputFormat. Polly
// PCM is 8 or 16 kHz and OpenAI's is 24 kHz, so pcm has no equivalent.
var pollyFormats = map[string]string{"": "mp3", "mp3": "mp3", "opus": "ogg_opus"}

// Polly bills at most 3,000 characters per SynthesizeSpeech call.
const maxPollyChars = 3000

func planPollySpeech(fields map[string]json.RawMessage, engine string) (speechPlan, error) {
	in, err := decodeSpeechRequest(fields)
	if err != nil {
		return speechPlan{}, err
	}
	if strings.TrimSpace(in.Input) == "" || utf8.RuneCountInString(in.Input) > maxPollyChars {
		return speechPlan{}, errors.New("input is 1-3000 characters on Amazon Polly")
	}
	if !pollyVoice.MatchString(in.Voice) {
		return speechPlan{}, errors.New("voice must be an Amazon Polly voice ID such as Joanna, not an OpenAI voice name")
	}
	format, ok := pollyFormats[in.ResponseFormat]
	if !ok {
		return speechPlan{}, errors.New("response_format is mp3 or opus on Amazon Polly")
	}
	if in.Speed != nil || in.Instructions != "" {
		return speechPlan{}, errors.New("speed and instructions are not supported on Amazon Polly")
	}
	payload, _ := json.Marshal(map[string]string{"Engine": engine, "OutputFormat": format, "Text": in.Input, "TextType": "text", "VoiceId": in.Voice})
	return speechPlan{path: "/v1/speech", contentType: "application/json", payload: payload}, nil
}

// pollyCharacters is the count Polly says it billed (x-amzn-RequestCharacters).
func pollyCharacters(h http.Header) *string {
	value := h.Get("x-amzn-RequestCharacters")
	if n, err := strconv.Atoi(value); err != nil || n < 0 {
		return nil
	}
	return &value
}

// Azure AI Speech text to speech: POST /cognitiveservices/v1 with SSML and
// the output format in a header. The voice is the Azure voice short name,
// whose first two parts are its locale; the target's model is the
// operator's name for the price of the voices behind it.
// https://learn.microsoft.com/azure/ai-services/speech-service/rest-text-to-speech

var azureVoice = lazyregexp.New(`^([A-Za-z]{2,3}-[A-Za-z0-9]{2,8})(-[A-Za-z0-9:]{1,64}){1,3}$`)

var azureFormats = map[string]string{
	"":     "audio-24khz-48kbitrate-mono-mp3",
	"mp3":  "audio-24khz-48kbitrate-mono-mp3",
	"opus": "ogg-24khz-16bit-mono-opus",
	"pcm":  "raw-24khz-16bit-mono-pcm",
	"wav":  "riff-24khz-16bit-mono-pcm",
}

func planAzureSpeech(fields map[string]json.RawMessage) (speechPlan, error) {
	in, err := decodeSpeechRequest(fields)
	if err != nil {
		return speechPlan{}, err
	}
	if strings.TrimSpace(in.Input) == "" {
		return speechPlan{}, errors.New("input is required")
	}
	match := azureVoice.FindStringSubmatch(in.Voice)
	if match == nil {
		return speechPlan{}, errors.New("voice must be an Azure voice short name such as en-US-AvaMultilingualNeural, not an OpenAI voice name")
	}
	format, ok := azureFormats[in.ResponseFormat]
	if !ok {
		return speechPlan{}, errors.New("response_format is mp3, opus, pcm or wav on Azure AI Speech")
	}
	if in.Instructions != "" {
		return speechPlan{}, errors.New("instructions are not supported on Azure AI Speech")
	}
	var text bytes.Buffer
	_ = xml.EscapeText(&text, []byte(in.Input))
	spoken := text.String()
	if in.Speed != nil {
		// The prosody rate is a multiplier of the voice's default, 0.5 to 2.
		if *in.Speed < 0.5 || *in.Speed > 2 {
			return speechPlan{}, errors.New("speed is 0.5-2 on Azure AI Speech")
		}
		spoken = `<prosody rate="` + strconv.FormatFloat(*in.Speed, 'f', -1, 64) + `">` + spoken + `</prosody>`
	}
	ssml := `<speak version="1.0" xmlns="http://www.w3.org/2001/10/synthesis" xml:lang="` + match[1] + `"><voice name="` + in.Voice + `">` + spoken + `</voice></speak>`
	return speechPlan{path: "/cognitiveservices/v1", contentType: "application/ssml+xml", payload: []byte(ssml), headers: http.Header{"X-Microsoft-Outputformat": {format}, "User-Agent": {"m7gtw"}}}, nil
}

// Gemini text to speech: streamGenerateContent with the AUDIO response
// modality. The answer is a stream of events whose inline data is 24 kHz
// 16-bit mono PCM, the same samples as OpenAI's pcm format; wav is that
// PCM behind a RIFF header. Gemini returns no compressed format and the
// gateway does not transcode, so mp3 (OpenAI's default) is refused.
// https://ai.google.dev/gemini-api/docs/speech-generation

// geminiVoices are the prebuilt voices of the Gemini TTS models.
var geminiVoices = []string{
	"Zephyr", "Puck", "Charon", "Kore", "Fenrir", "Leda", "Orus", "Aoede", "Callirrhoe", "Autonoe",
	"Enceladus", "Iapetus", "Umbriel", "Algieba", "Despina", "Erinome", "Algenib", "Rasalgethi", "Laomedeia", "Achernar",
	"Alnilam", "Schedar", "Gacrux", "Pulcherrima", "Achird", "Zubenelgenubi", "Vindemiatrix", "Sadachbia", "Sadaltager", "Sulafat",
}

func geminiVoice(name string) (string, bool) {
	for _, v := range geminiVoices {
		if strings.EqualFold(v, name) {
			return v, true
		}
	}
	return "", false
}

const maxGeminiSpeechInstructions = 1000

// geminiSpeechPrompt frames the text the way Gemini's speech models are
// prompted: a direction, a colon, the transcript. A bare transcript is read
// by the model as a message to answer, and it then refuses with "Model
// tried to generate text" (seen on a real call with "Hi."). The direction
// is the request's instructions, or the plain "Say"; it is part of the
// prompt Gemini bills.
func geminiSpeechPrompt(instructions, input string) string {
	direction := strings.TrimRight(strings.TrimSpace(instructions), " .:")
	if direction == "" {
		direction = "Say"
	}
	return direction + ": " + input
}

func planGeminiSpeech(fields map[string]json.RawMessage, model string) (speechPlan, error) {
	in, err := decodeSpeechRequest(fields)
	if err != nil {
		return speechPlan{}, err
	}
	if strings.TrimSpace(in.Input) == "" {
		return speechPlan{}, errors.New("input is required")
	}
	voice, ok := geminiVoice(in.Voice)
	if !ok {
		return speechPlan{}, errors.New("voice must be a Gemini prebuilt voice such as Kore, not an OpenAI voice name")
	}
	if in.ResponseFormat != "pcm" && in.ResponseFormat != "wav" {
		return speechPlan{}, errors.New("response_format must be pcm or wav on Gemini: it returns 24 kHz PCM only")
	}
	if in.Speed != nil {
		return speechPlan{}, errors.New("speed is not supported on Gemini text to speech; describe the pace in instructions")
	}
	if utf8.RuneCountInString(in.Instructions) > maxGeminiSpeechInstructions {
		return speechPlan{}, errors.New("instructions are at most 1000 characters on Gemini text to speech")
	}
	payload, _ := json.Marshal(map[string]any{
		"contents": []any{map[string]any{"parts": []any{map[string]string{"text": geminiSpeechPrompt(in.Instructions, in.Input)}}}},
		"generationConfig": map[string]any{
			"responseModalities": []string{"AUDIO"},
			"speechConfig":       map[string]any{"voiceConfig": map[string]any{"prebuiltVoiceConfig": map[string]string{"voiceName": voice}}},
		},
	})
	return speechPlan{path: "/models/" + url.PathEscape(model) + ":streamGenerateContent?alt=sse", contentType: "application/json", payload: payload, gemini: in.ResponseFormat}, nil
}

// geminiSpeechUsage is the usage the last event of a Gemini clip reports.
type geminiSpeechUsage struct {
	input, output *int64
}

// errGeminiSpeechStream is a Gemini speech stream that ended without its
// finish reason, or carried something other than audio: the provider's
// failure. errGeminiSpeechRefused is a clip Gemini itself ended early for
// its content (a safety stop, the output limit): the request's outcome,
// not an outage of the destination.
var (
	errGeminiSpeechStream  = errors.New("the Gemini speech stream ended without a complete clip")
	errGeminiSpeechRefused = errors.New("the provider ended the clip before the end of its text")
)

// geminiSpeechBody decodes a Gemini speech stream into its PCM. A stream
// that ends before a finish reason, or that carries an error or no audio,
// fails the read, so the relay records a cut clip instead of a whole one.
type geminiSpeechBody struct {
	upstream io.ReadCloser
	lines    *bufio.Reader
	pending  []byte
	finished bool
	audio    bool
	failed   error
	usage    *geminiSpeechUsage
}

// wavStreamHeader is a RIFF header for 24 kHz 16-bit mono PCM of unknown
// length: both sizes are the maximum, as a streamed WAV carries them.
func wavStreamHeader() []byte {
	h := make([]byte, 44)
	copy(h[0:], "RIFF")
	binary.LittleEndian.PutUint32(h[4:], 0xFFFFFFFF)
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1)
	binary.LittleEndian.PutUint16(h[22:], 1)
	binary.LittleEndian.PutUint32(h[24:], 24000)
	binary.LittleEndian.PutUint32(h[28:], 48000)
	binary.LittleEndian.PutUint16(h[32:], 2)
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], 0xFFFFFFFF)
	return h
}

// geminiSpeechLineLimit bounds one event: a few seconds of base64 PCM.
const geminiSpeechLineLimit = 16 << 20

// geminiSpeechResponse turns a successful Gemini speech answer into the
// audio answer the route relays. It reads the stream up to its first audio:
// a stream that ends before any is answered as an error instead, 422 when
// Gemini refused the text (the client's request cannot be spoken; no
// provider failure is counted) and 502 when the stream itself failed (a
// provider failure, which a fallback target may still answer).
func geminiSpeechResponse(upstream *http.Response, format string, usage *geminiSpeechUsage) *http.Response {
	body := &geminiSpeechBody{upstream: upstream.Body, lines: bufio.NewReaderSize(upstream.Body, 64<<10), usage: usage}
	for len(body.pending) == 0 && body.failed == nil {
		if err := body.next(); err != nil {
			body.failed = err
		}
	}
	if len(body.pending) == 0 {
		status, code, message := http.StatusBadGateway, "provider_response_invalid", "The provider's speech stream ended before any audio"
		if errors.Is(body.failed, errGeminiSpeechRefused) {
			status, code, message = http.StatusUnprocessableEntity, "speech_refused", "The provider refused to speak this text"
		}
		_ = upstream.Body.Close()
		refusal, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": "invalid_request_error", "code": code}})
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(refusal)), ContentLength: int64(len(refusal)), Request: upstream.Request}
	}
	contentType := "audio/pcm;rate=24000"
	if format == "wav" {
		contentType = "audio/wav"
		body.pending = append(wavStreamHeader(), body.pending...)
	}
	out := *upstream
	out.Header = upstream.Header.Clone()
	out.Header.Set("Content-Type", contentType)
	out.Header.Del("Content-Length")
	out.ContentLength = -1
	out.Body = body
	return &out
}

func (b *geminiSpeechBody) Close() error { return b.upstream.Close() }

func (b *geminiSpeechBody) Read(p []byte) (int, error) {
	for len(b.pending) == 0 {
		if b.failed != nil {
			return 0, b.failed
		}
		if err := b.next(); err != nil {
			b.failed = err
		}
	}
	n := copy(p, b.pending)
	b.pending = b.pending[n:]
	return n, nil
}

// next reads one event into pending, or returns the end of the stream.
func (b *geminiSpeechBody) next() error {
	line, err := b.readLine()
	if err != nil {
		if err == io.EOF {
			if b.finished && b.audio {
				return io.EOF
			}
			return errGeminiSpeechStream
		}
		return err
	}
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return nil
	}
	var event struct {
		Error      json.RawMessage `json:"error"`
		Candidates []struct {
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []struct {
					InlineData *struct {
						Data string `json:"data"`
					} `json:"inlineData"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		PromptFeedback *struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
		Usage *struct {
			Prompt     *int64 `json:"promptTokenCount"`
			Candidates *int64 `json:"candidatesTokenCount"`
		} `json:"usageMetadata"`
	}
	if json.Unmarshal(bytes.TrimSpace(data), &event) != nil || len(event.Error) > 0 {
		return errGeminiSpeechStream
	}
	if event.PromptFeedback != nil && event.PromptFeedback.BlockReason != "" {
		// The prompt was blocked: no candidate will follow.
		return errGeminiSpeechRefused
	}
	for _, candidate := range event.Candidates {
		for _, part := range candidate.Content.Parts {
			if part.InlineData == nil {
				continue
			}
			pcm, err := base64.StdEncoding.DecodeString(part.InlineData.Data)
			if err != nil {
				return errGeminiSpeechStream
			}
			if len(pcm) > 0 {
				b.audio = true
				b.pending = append(b.pending, pcm...)
			}
		}
		switch candidate.FinishReason {
		case "":
		case "STOP":
			b.finished = true
		default:
			// MAX_TOKENS, SAFETY and the rest end a clip before its text did.
			return errGeminiSpeechRefused
		}
	}
	if event.Usage != nil && b.usage != nil {
		b.usage.input, b.usage.output = event.Usage.Prompt, event.Usage.Candidates
	}
	return nil
}

func (b *geminiSpeechBody) readLine() ([]byte, error) {
	var line []byte
	for {
		part, err := b.lines.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > geminiSpeechLineLimit {
			return nil, errGeminiSpeechStream
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && (err != io.EOF || len(line) == 0) {
			return nil, err
		}
		return line, nil
	}
}
