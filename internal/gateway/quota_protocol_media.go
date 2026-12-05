package gateway

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"io"
	"math/big"
	"mime"
	"mime/multipart"
)

func quotaMediaRequest(c *config.Config, p *config.Provider, capability string, body map[string]any, a store.QuotaAdmission) (store.QuotaAdmission, string) {
	// Cohere rerank has the same body and billed units on a native Cohere v2
	// connection as on an openai passthrough to /v2/rerank.
	if !c.Features["quota_media"] || p.Protocol != "openai" && (p.Protocol != "cohere" || capability != "rerank") {
		return a, "unsupported_media_profile"
	}
	switch capability {
	case "images":
		if gptImageModel(a.UpstreamModel) {
			return quotaImageTokenRequest(c, p, body, 0, 0, a)
		}
		if a.UpstreamModel != "dall-e-3" && a.UpstreamModel != "dall-e-2" {
			return a, "image_token_pricing_requires_separate_profile"
		}
		if !quotaKeys(body, "model", "prompt", "n", "size", "quality", "style", "response_format", "user") {
			return a, "unsupported_parameter"
		}
		if prompt, ok := body["prompt"].(string); !ok || prompt == "" || len(prompt) > 32000 {
			return a, "invalid_prompt"
		}
		n, ok := quotaOutput(body["n"])
		if !ok || n > 10 || (a.UpstreamModel == "dall-e-3" && n != 1) {
			return a, "explicit_image_count_required"
		}
		size, ok := body["size"].(string)
		if !ok {
			return a, "explicit_image_size_required"
		}
		quality, ok := body["quality"].(string)
		if !ok {
			return a, "explicit_image_quality_required"
		}
		if a.UpstreamModel == "dall-e-3" {
			if (size != "1024x1024" && size != "1024x1792" && size != "1792x1024") || (quality != "standard" && quality != "hd") {
				return a, "unsupported_image_variant"
			}
		} else if (size != "256x256" && size != "512x512" && size != "1024x1024") || quality != "standard" {
			return a, "unsupported_image_variant"
		}
		if format, exists := body["response_format"]; exists && format != "url" && format != "b64_json" {
			return a, "unsupported_image_response"
		}
		a.Unit, a.Variant, a.UnitCount = "image", size+"_"+quality, n*1000000
		return a, ""
	case "rerank":
		if !quotaKeys(body, "model", "query", "documents", "top_n", "max_tokens_per_doc", "return_documents") {
			return a, "unsupported_parameter"
		}
		query, ok := body["query"].(string)
		if !ok || query == "" || len(query) > 64000 {
			return a, "invalid_query"
		}
		documents, ok := body["documents"].([]any)
		if !ok || len(documents) < 1 || len(documents) > 1000 {
			return a, "invalid_documents"
		}
		chunks := int64(0)
		for _, item := range documents {
			document, ok := item.(string)
			if !ok || document == "" || len(document) > 100000 {
				return a, "text_documents_only"
			}
			chunks += int64((len(query) + len(document) + 499) / 500)
		}
		if top, exists := body["top_n"]; exists {
			n, ok := quotaOutput(top)
			if !ok || n > int64(len(documents)) {
				return a, "invalid_top_n"
			}
		}
		a.Unit, a.Variant, a.UnitCount = "rerank_search", "cohere_v2", ((chunks+99)/100)*1000000
		return a, ""
	}
	return a, "unsupported_media_profile"
}
func quotaMultipartProfile(c *config.Config, m *config.Model, payload []byte, contentType string) (store.QuotaAdmission, string) {
	a := store.QuotaAdmission{}
	if m == nil || len(m.Targets) != 1 || m.Retry != nil || m.Cache != nil || !c.Features["quota_media"] {
		return a, "unsupported_media_profile"
	}
	target := m.Targets[0]
	var provider *config.Provider
	for i := range c.Providers {
		if c.Providers[i].ID == target.Provider {
			provider = &c.Providers[i]
			break
		}
	}
	if provider == nil || provider.Protocol != "openai" || target.Model != "whisper-1" {
		return a, "unsupported_audio_profile"
	}
	a.ProviderID, a.UpstreamModel, a.Connection = provider.ID, target.Model, config.QuotaConnection(*provider)
	media, params, err := mime.ParseMediaType(contentType)
	if err != nil || media != "multipart/form-data" || params["boundary"] == "" {
		return a, "invalid_multipart"
	}
	reader := multipart.NewReader(bytes.NewReader(payload), params["boundary"])
	fields := map[string]bool{}
	var duration int64
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return a, "invalid_multipart"
		}
		name := part.FormName()
		if fields[name] || len(fields) >= 8 {
			return a, "duplicate_or_excessive_fields"
		}
		fields[name] = true
		value, err := io.ReadAll(io.LimitReader(part, (8<<20)+1))
		if err != nil || len(value) > 8<<20 {
			return a, "invalid_multipart"
		}
		switch name {
		case "model":
			if string(value) != m.ID {
				return a, "invalid_model"
			}
		case "response_format":
			if string(value) != "verbose_json" {
				return a, "duration_response_required"
			}
		case "file":
			duration, err = quotaWAVDuration(value)
			if err != nil {
				return a, "pcm_wav_required"
			}
		case "language", "prompt":
			if len(value) > 32000 {
				return a, "audio_parameter_limit"
			}
		case "temperature":
			if string(value) != "0" {
				return a, "unsupported_audio_temperature"
			}
		default:
			return a, "unsupported_audio_parameter"
		}
	}
	if !fields["model"] || !fields["response_format"] || !fields["file"] || duration <= 0 {
		return a, "missing_audio_field"
	}
	// Whisper duration billing rounds an input to whole seconds. Reserve the
	// parsed PCM duration rounded up, then settle only reported usage.seconds.
	a.Unit, a.Variant, a.UnitCount = "audio_second", "whisper_duration", ((duration+999999)/1000000)*1000000
	return a, ""
}
func quotaWAVDuration(data []byte) (int64, error) {
	invalid := func() (int64, error) { return 0, io.ErrUnexpectedEOF }
	if len(data) < 44 || len(data) > 8<<20 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" || uint64(binary.LittleEndian.Uint32(data[4:8]))+8 != uint64(len(data)) {
		return invalid()
	}
	var byteRate, blockAlignment uint32
	var size uint32
	fmtSeen, dataSeen := false, false
	for offset := 12; offset < len(data); {
		if offset > len(data)-8 {
			return invalid()
		}
		name := string(data[offset : offset+4])
		length := uint64(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		offset += 8
		if length > uint64(len(data)-offset) { // #nosec G115 -- int to uint64 of a non-negative length
			return invalid()
		}
		chunk := data[offset : offset+int(length)] // #nosec G115 -- length was checked against the remaining bytes
		switch name {
		case "fmt ":
			if fmtSeen || len(chunk) != 16 || binary.LittleEndian.Uint16(chunk[:2]) != 1 {
				return invalid()
			}
			fmtSeen = true
			channels := uint32(binary.LittleEndian.Uint16(chunk[2:4]))
			rate := binary.LittleEndian.Uint32(chunk[4:8])
			align := uint32(binary.LittleEndian.Uint16(chunk[12:14]))
			bits := uint32(binary.LittleEndian.Uint16(chunk[14:16]))
			byteRate = binary.LittleEndian.Uint32(chunk[8:12])
			blockAlignment = align
			if channels < 1 || channels > 2 || rate < 8000 || rate > 192000 || (bits != 8 && bits != 16 && bits != 24 && bits != 32) || align != channels*bits/8 || byteRate != rate*align {
				return invalid()
			}
		case "data":
			if dataSeen || length == 0 {
				return invalid()
			}
			dataSeen = true
			size = uint32(length) // #nosec G115 -- length came from a uint32 field
		}
		offset += int(length) // #nosec G115 -- length was checked against the remaining bytes
		if length%2 == 1 {
			offset++
			if offset > len(data) {
				return invalid()
			}
		}
	}
	if !fmtSeen || !dataSeen || byteRate == 0 || blockAlignment == 0 || size%blockAlignment != 0 {
		return invalid()
	}
	duration := (int64(size)*1000000 + int64(byteRate) - 1) / int64(byteRate)
	if duration <= 0 || duration > 1000000000000 {
		return invalid()
	}
	return duration, nil
}
func quotaDecimalMicros(value any) (int64, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	rat, ok := new(big.Rat).SetString(string(number))
	if !ok || rat.Sign() < 0 {
		return 0, false
	}
	rat.Mul(rat, big.NewRat(1000000, 1))
	if !rat.IsInt() || !rat.Num().IsInt64() {
		return 0, false
	}
	n := rat.Num().Int64()
	return n, n <= 1000000000000
}
func quotaMediaResponse(q *quotaRequest, body map[string]any) (int64, bool) {
	if _, exists := body["error"]; exists {
		return 0, false
	}
	if _, exists := body["errors"]; exists {
		return 0, false
	}
	switch q.reservation.Unit {
	case "image":
		if _, exists := body["usage"]; exists {
			return 0, false
		}
		values, ok := body["data"].([]any)
		if !ok || len(values) < 1 || len(values) > 10 {
			return 0, false
		}
		for _, item := range values {
			image, ok := item.(map[string]any)
			if !ok {
				return 0, false
			}
			url, urlOK := image["url"].(string)
			base64, base64OK := image["b64_json"].(string)
			if (!urlOK || url == "") && (!base64OK || base64 == "") {
				return 0, false
			}
		}
		return int64(len(values)) * 1000000, true
	case "audio_second":
		if _, ok := body["text"].(string); !ok {
			return 0, false
		}
		usage, ok := body["usage"].(map[string]any)
		if !ok || !quotaKeys(usage, "type", "seconds") || usage["type"] != "duration" {
			return 0, false
		}
		return quotaDecimalMicros(usage["seconds"])
	case "rerank_search":
		results, ok := body["results"].([]any)
		if !ok || len(results) < 1 || len(results) > 1000 {
			return 0, false
		}
		seen := map[int64]bool{}
		for _, item := range results {
			r, ok := item.(map[string]any)
			if !ok {
				return 0, false
			}
			index, ok := quotaCount(r["index"])
			if !ok || seen[index] {
				return 0, false
			}
			seen[index] = true
			if _, ok := r["relevance_score"].(json.Number); !ok {
				return 0, false
			}
		}
		meta, ok := body["meta"].(map[string]any)
		if !ok {
			return 0, false
		}
		units, ok := meta["billed_units"].(map[string]any)
		if !ok || !quotaKeys(units, "search_units") {
			return 0, false
		}
		return quotaDecimalMicros(units["search_units"])
	}
	return 0, false
}
