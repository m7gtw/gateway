package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Voice discovery (speech_voices): GET /v1/audio/voices lists the
// voices of the speech aliases the key may use, per provider and model. A
// voice comes from the alias's own declaration (models[].speech.voices),
// from the provider's voice list (ElevenLabs, Amazon Polly, Azure AI
// Speech) or from the documented voices of a model (OpenAI, Gemini), in
// that order. The listing grants nothing: the speech route still applies
// every check of its own.

// speechVoice is one voice of one target.
type speechVoice struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Alias    string `json:"model"`
	Provider string `json:"provider"`
	// Upstream is the target's model, shown only where the operator shows
	// it on inference answers (server.response_headers.served_target).
	Upstream  string   `json:"provider_model,omitempty"`
	Languages []string `json:"languages,omitempty"`
	Gender    string   `json:"gender,omitempty"`
	// Source says where the voice comes from: declared, provider or built_in.
	Source string `json:"source"`
}

// speechVoiceGap is a target whose voices could not be listed.
type speechVoiceGap struct {
	Alias    string `json:"model"`
	Provider string `json:"provider"`
	Upstream string `json:"provider_model,omitempty"`
	// Reason is unknown_model (no list exists for it; declare
	// speech.voices), provider_disabled (its adapter flag is off) or
	// provider_unavailable (the provider's list could not be read).
	Reason string `json:"reason"`
}

// openAIVoices are the documented voices of OpenAI's speech models. OpenAI
// has no route that lists them.
var openAIVoices = map[string][]string{
	"tts-1":           {"alloy", "ash", "coral", "echo", "fable", "nova", "onyx", "sage", "shimmer"},
	"tts-1-hd":        {"alloy", "ash", "coral", "echo", "fable", "nova", "onyx", "sage", "shimmer"},
	"gpt-4o-mini-tts": {"alloy", "ash", "ballad", "coral", "echo", "fable", "nova", "onyx", "sage", "shimmer", "verse", "marin", "cedar"},
}

const (
	speechVoiceCacheTTL = 5 * time.Minute
	// A failed read is remembered briefly, so a provider that is down is
	// not called again, with the operator's credential, by every request.
	speechVoiceFailureTTL = 30 * time.Second
	// One listing, whatever its number of targets, waits this long at most.
	speechVoiceDeadline  = 10 * time.Second
	speechVoiceCacheSize = 64
	speechVoiceListLimit = 8 << 20
	speechVoiceMax       = 2000
)

// speechVoiceCache keeps the last list read from each provider for a few
// minutes, so a console form or a client that lists voices per request
// does not call the provider every time. Bounded; a failed read is kept
// for speechVoiceFailureTTL only.
type speechVoiceCache struct {
	mu      sync.Mutex
	entries map[string]speechVoiceEntry
}

type speechVoiceEntry struct {
	at     time.Time
	voices []speechVoice
	failed bool
}

func (e speechVoiceEntry) fresh(now time.Time) bool {
	ttl := speechVoiceCacheTTL
	if e.failed {
		ttl = speechVoiceFailureTTL
	}
	return now.Sub(e.at) < ttl
}

func (c *speechVoiceCache) get(key string, now time.Time) (voices []speechVoice, failed, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, found := c.entries[key]
	if !found || !e.fresh(now) {
		return nil, false, false
	}
	return e.voices, e.failed, true
}

func (c *speechVoiceCache) put(key string, voices []speechVoice, failed bool, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]speechVoiceEntry{}
	}
	for k, e := range c.entries {
		if !e.fresh(now) {
			delete(c.entries, k)
		}
	}
	if len(c.entries) >= speechVoiceCacheSize {
		oldest, at := "", now
		for k, e := range c.entries {
			if oldest == "" || e.at.Before(at) {
				oldest, at = k, e.at
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[key] = speechVoiceEntry{at: now, voices: voices, failed: failed}
}

func (s *Server) speechVoices(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !c.Features["speech_voices"] {
		problem(w, http.StatusNotFound, "feature_disabled", "Voice discovery is disabled")
		return
	}
	if !s.inferenceEnabled(w, r, "audio_speech") {
		return
	}
	k := s.callerFor(w, r, "route:audio_speech")
	if k == nil {
		return
	}
	var models []listedModel
	if alias := r.URL.Query().Get("model"); alias != "" {
		// As GET /v1/models/{id}: an alias outside the key is not found,
		// never forbidden, so it cannot be probed.
		model, _ := c.ResolveModel(alias)
		if !allowed(k, alias) || model == nil || model.Disabled || !model.Supports("audio_speech") || !modelPlanVisible(r, c, model) {
			problem(w, http.StatusNotFound, "model_not_found", "Unknown speech model")
			return
		}
		models = []listedModel{{id: alias, model: *model}}
	} else {
		for _, m := range declaredModels(r, c, k) {
			if m.model.Supports("audio_speech") && !config.IsWildcardAlias(m.id) {
				models = append(models, m)
			}
		}
	}
	voices, gaps := []speechVoice{}, []speechVoiceGap{}
	// timeout-policy:outbound the providers' voice listings, one wait for all targets
	ctx, cancel := context.WithTimeout(r.Context(), speechVoiceDeadline)
	defer cancel()
	// The provider's model of a target is shown only where the operator
	// shows it on inference answers; the connection ID always is
	// (X-Gateway-Provider).
	upstream := func(model string) string {
		if c.Server.ResponseHeaders.ServedTarget {
			return model
		}
		return ""
	}
	for _, m := range models {
		for _, target := range m.model.Targets {
			var provider *config.Provider
			for i := range c.Providers {
				if c.Providers[i].ID == target.Provider {
					provider = &c.Providers[i]
				}
			}
			if provider == nil {
				continue
			}
			listed, reason := s.targetVoices(ctx, c, &m.model, provider, target.Model)
			if reason != "" {
				gaps = append(gaps, speechVoiceGap{Alias: m.id, Provider: provider.ID, Upstream: upstream(target.Model), Reason: reason})
				continue
			}
			for _, v := range listed {
				v.Alias, v.Provider, v.Upstream = m.id, provider.ID, upstream(target.Model)
				voices = append(voices, v)
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": voices, "unavailable": gaps})
}

// targetVoices lists the voices of one target, or says why it cannot.
func (s *Server) targetVoices(ctx context.Context, c *config.Config, m *config.Model, p *config.Provider, model string) ([]speechVoice, string) {
	if m.Speech != nil && len(m.Speech.Voices) > 0 {
		out := make([]speechVoice, 0, len(m.Speech.Voices))
		for _, id := range m.Speech.Voices {
			out = append(out, speechVoice{ID: id, Source: "declared"})
		}
		return out, ""
	}
	adapter, flag := speechAdapter(p)
	if flag != "" && !c.Features[flag] {
		return nil, "provider_disabled"
	}
	builtIn := func(ids []string) []speechVoice {
		out := make([]speechVoice, 0, len(ids))
		for _, id := range ids {
			out = append(out, speechVoice{ID: id, Source: "built_in"})
		}
		return out
	}
	var path string
	var decode func([]byte) ([]speechVoice, string, error)
	switch {
	case adapter == "gemini":
		return builtIn(geminiVoices), ""
	case adapter == "polly":
		path, decode = "/v1/voices?Engine="+url.QueryEscape(model), decodePollyVoices
	case adapter == "azure":
		path, decode = "/cognitiveservices/voices/list", decodeAzureVoices
	case p.Protocol == "elevenlabs":
		path, decode = "/v1/voices", decodeElevenLabsVoices
	default:
		if ids, ok := openAIVoices[model]; ok {
			return builtIn(ids), ""
		}
		return nil, "unknown_model"
	}
	key := p.ID + "\x00" + p.BaseURL + "\x00" + path
	now := time.Now()
	if cached, failed, ok := s.voiceCache.get(key, now); ok {
		if failed {
			return nil, "provider_unavailable"
		}
		return cached, ""
	}
	voices, err := s.readProviderVoices(ctx, p, path, decode)
	if err != nil {
		s.log.WarnContext(ctx, "speech_voices_unavailable", "provider", p.ID, "error", upstreamCause(err))
		if ctx.Err() == nil {
			// The caller leaving, or the listing's own deadline, says
			// nothing about the provider.
			s.voiceCache.put(key, nil, true, now)
		}
		return nil, "provider_unavailable"
	}
	s.voiceCache.put(key, voices, false, now)
	return voices, ""
}

var errSpeechVoiceList = errors.New("the provider's voice list could not be read")

// readProviderVoices reads a provider's voice list, following its paging,
// with the connection's own credential and network profile.
func (s *Server) readProviderVoices(ctx context.Context, p *config.Provider, path string, decode func([]byte) ([]speechVoice, string, error)) ([]speechVoice, error) {
	var all []speechVoice
	next := path
	for page := 0; page < 20 && next != ""; page++ {
		resp, err := s.forwardMethod(ctx, http.MethodGet, p, next, "", nil)
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, speechVoiceListLimit+1))
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK || len(raw) > speechVoiceListLimit {
			return nil, errSpeechVoiceList
		}
		voices, token, err := decode(raw)
		if err != nil {
			return nil, errSpeechVoiceList
		}
		all = append(all, voices...)
		next = ""
		if token != "" {
			separator := "?"
			if strings.Contains(path, "?") {
				separator = "&"
			}
			next = path + separator + "NextToken=" + url.QueryEscape(token)
		}
		if len(all) >= speechVoiceMax {
			all = all[:speechVoiceMax]
			break
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	return all, nil
}

func decodeElevenLabsVoices(raw []byte) ([]speechVoice, string, error) {
	var in struct {
		Voices []struct {
			ID     string            `json:"voice_id"`
			Name   string            `json:"name"`
			Labels map[string]string `json:"labels"`
		} `json:"voices"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || in.Voices == nil {
		return nil, "", errSpeechVoiceList
	}
	out := make([]speechVoice, 0, len(in.Voices))
	for _, v := range in.Voices {
		if !elevenLabsVoice.MatchString(v.ID) {
			continue
		}
		voice := speechVoice{ID: v.ID, Name: boundedVoiceText(v.Name), Gender: boundedVoiceText(v.Labels["gender"]), Source: "provider"}
		if language := boundedVoiceText(v.Labels["language"]); language != "" {
			voice.Languages = []string{language}
		}
		out = append(out, voice)
	}
	return out, "", nil
}

func decodePollyVoices(raw []byte) ([]speechVoice, string, error) {
	var in struct {
		Voices []struct {
			ID         string   `json:"Id"`
			Name       string   `json:"Name"`
			Gender     string   `json:"Gender"`
			Language   string   `json:"LanguageCode"`
			Additional []string `json:"AdditionalLanguageCodes"`
		} `json:"Voices"`
		NextToken string `json:"NextToken"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || in.Voices == nil {
		return nil, "", errSpeechVoiceList
	}
	out := make([]speechVoice, 0, len(in.Voices))
	for _, v := range in.Voices {
		if !pollyVoice.MatchString(v.ID) {
			continue
		}
		voice := speechVoice{ID: v.ID, Name: boundedVoiceText(v.Name), Gender: strings.ToLower(boundedVoiceText(v.Gender)), Source: "provider"}
		for _, language := range append([]string{v.Language}, v.Additional...) {
			if language = boundedVoiceText(language); language != "" && len(voice.Languages) < 16 {
				voice.Languages = append(voice.Languages, language)
			}
		}
		out = append(out, voice)
	}
	return out, in.NextToken, nil
}

func decodeAzureVoices(raw []byte) ([]speechVoice, string, error) {
	var in []struct {
		ShortName string   `json:"ShortName"`
		Name      string   `json:"DisplayName"`
		Gender    string   `json:"Gender"`
		Locale    string   `json:"Locale"`
		Secondary []string `json:"SecondaryLocaleList"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || in == nil {
		return nil, "", errSpeechVoiceList
	}
	out := make([]speechVoice, 0, len(in))
	for _, v := range in {
		if !azureVoice.MatchString(v.ShortName) {
			continue
		}
		voice := speechVoice{ID: v.ShortName, Name: boundedVoiceText(v.Name), Gender: strings.ToLower(boundedVoiceText(v.Gender)), Source: "provider"}
		for _, language := range append([]string{v.Locale}, v.Secondary...) {
			if language = boundedVoiceText(language); language != "" && len(voice.Languages) < 16 {
				voice.Languages = append(voice.Languages, language)
			}
		}
		out = append(out, voice)
	}
	return out, "", nil
}

// boundedVoiceText keeps a provider's label printable and short: it is
// shown to clients and in the console as is.
func boundedVoiceText(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 128 {
		return ""
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return value
}
