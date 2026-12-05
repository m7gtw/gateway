package config

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Speech delivery of models[].speech.delivery. A speech clip is
// relayed to the client as the provider sends it; a provider that cuts the
// clip then aborts the client's connection, so a truncated clip is never
// mistaken for a whole one.
//
// stream (the default, also the empty value) is that relay. buffer reads the
// whole clip first and sends it with its length, or answers an error when
// the provider cut it: the client waits for the last byte before its first,
// and never receives part of a clip. buffer is read only while the
// speech_buffer flag is on.
const (
	SpeechDeliveryStream = "stream"
	SpeechDeliveryBuffer = "buffer"

	// DefaultSpeechBufferMiB bounds the memory one buffered clip may hold;
	// a longer clip is refused (502) instead of being delivered in part.
	DefaultSpeechBufferMiB = 32
	MinSpeechBufferMiB     = 1
	MaxSpeechBufferMiB     = 256

	maxSpeechVoices = 256
)

// SpeechPolicy tunes how an audio_speech alias delivers and describes its
// clips.
type SpeechPolicy struct {
	// Delivery is stream (default) or buffer (speech_buffer).
	Delivery string `yaml:"delivery,omitempty" json:"delivery,omitempty"`
	// BufferMaxMiB is the largest clip buffer keeps; zero means
	// DefaultSpeechBufferMiB.
	BufferMaxMiB int `yaml:"buffer_max_mib,omitempty" json:"buffer_max_mib,omitempty"`
	// Voices are the voices the operator declares for this alias, listed by
	// voice discovery (speech_voices) instead of the built-in or provider
	// list: the way to describe a self-hosted speech server.
	Voices []string `yaml:"voices,omitempty" json:"voices,omitempty"`
}

var speechVoiceName = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// CloneSpeechPolicy returns an independent copy.
func CloneSpeechPolicy(p *SpeechPolicy) *SpeechPolicy {
	if p == nil {
		return nil
	}
	out := *p
	out.Voices = slices.Clone(p.Voices)
	return &out
}

// BuffersSpeech reports whether the alias asks for whole clips only. The
// caller checks the speech_buffer flag.
func (m Model) BuffersSpeech() bool {
	return m.Speech != nil && m.Speech.Delivery == SpeechDeliveryBuffer
}

// SpeechBufferBytes is the largest clip the alias buffers.
func (m Model) SpeechBufferBytes() int64 {
	mib := DefaultSpeechBufferMiB
	if m.Speech != nil && m.Speech.BufferMaxMiB > 0 {
		mib = m.Speech.BufferMaxMiB
	}
	return int64(mib) << 20
}

// validateSpeech checks models[].speech whatever the flags say, so turning
// a flag on never activates a value that was never valid.
func validateSpeech(m Model) error {
	p := m.Speech
	if p == nil {
		return nil
	}
	if m.AutoRoute != nil || m.IsAlias() {
		return fmt.Errorf("model %q: speech applies to the alias that serves the clip, not to an auto route or an alias_of entry", m.ID)
	}
	if !m.Supports("audio_speech") {
		return fmt.Errorf("model %q: speech applies only to aliases with the audio_speech capability", m.ID)
	}
	switch p.Delivery {
	case "", SpeechDeliveryStream, SpeechDeliveryBuffer:
	default:
		return fmt.Errorf("model %q: speech.delivery must be stream or buffer", m.ID)
	}
	if p.BufferMaxMiB != 0 && (p.BufferMaxMiB < MinSpeechBufferMiB || p.BufferMaxMiB > MaxSpeechBufferMiB) {
		return fmt.Errorf("model %q: speech.buffer_max_mib must be %d-%d", m.ID, MinSpeechBufferMiB, MaxSpeechBufferMiB)
	}
	if len(p.Voices) > maxSpeechVoices {
		return fmt.Errorf("model %q: speech.voices lists at most %d voices", m.ID, maxSpeechVoices)
	}
	seen := map[string]bool{}
	for _, v := range p.Voices {
		if !speechVoiceName.MatchString(v) || seen[v] {
			return fmt.Errorf("model %q: speech.voices entries are unique names of 1-128 letters, digits, dot, underscore, colon or hyphen", m.ID)
		}
		seen[v] = true
	}
	return nil
}

// The speech adapters, each behind its own flag: the protocol (or,
// for Gemini, the audio_speech capability on the gemini protocol) says which
// one serves a target.
const (
	ProtocolPolly       = "polly"
	ProtocolAzureSpeech = "azure_speech"
)

// PollyEngines are the Amazon Polly engines; a polly target's model names one.
var PollyEngines = []string{"standard", "neural", "long-form", "generative"}

// pollyHost is the only host a Polly SigV4 signature is sent to; the
// second group is the region the signature must name.
var pollyHost = lazyregexp.New(`^polly(-fips)?\.([a-z]{2}(-gov)?-[a-z]+-[0-9])\.amazonaws\.com(\.cn)?$`)

// validateSpeechProvider checks the connection of a speech-only protocol.
func validateSpeechProvider(p Provider) error {
	switch p.Protocol {
	case ProtocolPolly:
		u, _ := url.Parse(p.BaseURL)
		if u == nil || u.Scheme != "https" || strings.Trim(u.Path, "/") != "" || !pollyHost.MatchString(u.Hostname()) || p.AuthType() != "aws_sigv4" {
			return fmt.Errorf("provider %q: polly needs base_url https://polly.<region>.amazonaws.com and aws_sigv4", p.ID)
		}
	case ProtocolAzureSpeech:
		if p.AuthType() != "header" && p.AuthType() != "bearer" {
			return fmt.Errorf("provider %q: azure_speech needs the resource key in a header (Ocp-Apim-Subscription-Key) or a bearer token", p.ID)
		}
	}
	return nil
}
