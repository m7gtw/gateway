package gateway

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// ElevenLabs text to speech: /v1/audio/speech in the OpenAI
// form becomes POST /v1/text-to-speech/{voice} with the model as model_id.
// The answer is the audio itself, passed through as OpenAI's speech route
// answers. The voice is an ElevenLabs voice ID; OpenAI's voice names
// (alloy, nova...) do not exist there and are refused before the call.

var elevenLabsVoice = lazyregexp.New(`^[A-Za-z0-9]{8,64}$`)

// elevenLabsFormats maps OpenAI's response_format to ElevenLabs'
// output_format; formats without an equivalent are refused.
var elevenLabsFormats = map[string]string{
	"":     "mp3_44100_128",
	"mp3":  "mp3_44100_128",
	"opus": "opus_48000_128",
	"pcm":  "pcm_24000",
}

const maxElevenLabsChars = 5000

type elevenLabsSpeech struct {
	path    string
	payload []byte
}

func planElevenLabsSpeech(fields map[string]json.RawMessage, model string) (elevenLabsSpeech, error) {
	body, _ := json.Marshal(fields)
	var in struct {
		Input          string   `json:"input"`
		Voice          string   `json:"voice"`
		ResponseFormat string   `json:"response_format"`
		Speed          *float64 `json:"speed"`
		Instructions   string   `json:"instructions"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return elevenLabsSpeech{}, errors.New("speech request is not valid JSON")
	}
	if strings.TrimSpace(in.Input) == "" || utf8.RuneCountInString(in.Input) > maxElevenLabsChars {
		return elevenLabsSpeech{}, errors.New("input is 1-5000 characters on ElevenLabs")
	}
	if !elevenLabsVoice.MatchString(in.Voice) {
		return elevenLabsSpeech{}, errors.New("voice must be an ElevenLabs voice ID, not an OpenAI voice name")
	}
	format, ok := elevenLabsFormats[in.ResponseFormat]
	if !ok {
		return elevenLabsSpeech{}, errors.New("response_format is mp3, opus or pcm on ElevenLabs")
	}
	if in.Instructions != "" {
		return elevenLabsSpeech{}, errors.New("instructions are not supported on ElevenLabs")
	}
	out := map[string]any{"text": in.Input, "model_id": model}
	if in.Speed != nil {
		// ElevenLabs accepts 0.7 to 1.2; OpenAI's wider range is refused.
		if *in.Speed < 0.7 || *in.Speed > 1.2 {
			return elevenLabsSpeech{}, errors.New("speed is 0.7-1.2 on ElevenLabs")
		}
		out["voice_settings"] = map[string]any{"speed": *in.Speed}
	}
	payload, _ := json.Marshal(out)
	return elevenLabsSpeech{path: "/v1/text-to-speech/" + url.PathEscape(in.Voice) + "?output_format=" + format, payload: payload}, nil
}
