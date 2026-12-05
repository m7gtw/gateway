package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"net"
	"net/url"
	"strings"
	"unicode/utf16"
)

var quotaRunwayID = lazyregexp.New(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
var quotaVideoIdempotency = lazyregexp.New(`^[A-Za-z0-9_-]{16,128}$`)

func quotaVideoRequest(c *config.Config, p *config.Provider, body map[string]any, a store.QuotaAdmission) (store.QuotaAdmission, string) {
	if !c.Features["quota_video"] || !c.Features["quota_media"] || p.Protocol != "runway" || p.APIVersion != "2024-11-06" || a.UpstreamModel != "gen4.5" {
		return a, "unsupported_video_profile"
	}
	if !quotaKeys(body, "model", "promptText", "ratio", "duration", "seed", "outputFormat") {
		return a, "unsupported_video_parameter"
	}
	prompt, ok := body["promptText"].(string)
	if !ok || len(utf16.Encode([]rune(prompt))) < 1 || len(utf16.Encode([]rune(prompt))) > 1000 {
		return a, "invalid_video_prompt"
	}
	ratio, ok := body["ratio"].(string)
	if !ok || (ratio != "1280:720" && ratio != "720:1280") {
		return a, "unsupported_video_ratio"
	}
	seconds, ok := quotaCount(body["duration"])
	if !ok || seconds < 2 || seconds > 10 {
		return a, "explicit_video_duration_required"
	}
	if format, present := body["outputFormat"]; present && format != "mp4" {
		return a, "unsupported_video_output_format"
	}
	if seed, present := body["seed"]; present {
		n, ok := quotaCount(seed)
		if !ok || n > 4294967295 {
			return a, "invalid_video_seed"
		}
	}
	a.Unit, a.Variant, a.UnitCount = "video_second", "runway_gen45_mp4", seconds*1000000
	return a, ""
}
func quotaVideoProviderID(raw []byte) (string, bool) {
	body, e := jwtJSONObject(raw)
	if e != nil {
		return "", false
	}
	id, ok := body["id"].(string)
	if !ok || !quotaRunwayID.MatchString(id) {
		return "", false
	}
	if _, present := body["errors"]; present {
		return "", false
	}
	if _, present := body["error"]; present {
		return "", false
	}
	return id, true
}

// Only this finite text-to-video profile can prove the requested billable
// duration. Provider success is not a token measurement or a financial invoice.
func quotaVideoStatus(raw []byte, expected string) (string, bool) {
	body, e := jwtJSONObject(raw)
	if e != nil {
		return "", false
	}
	if _, present := body["error"]; present {
		return "", false
	}
	if _, present := body["errors"]; present {
		return "", false
	}
	if body["id"] != expected {
		return "", false
	}
	status, ok := body["status"].(string)
	if !ok {
		return "", false
	}
	switch status {
	case "PENDING", "THROTTLED":
		return "queued", true
	case "RUNNING":
		return "running", true
	case "FAILED":
		return "failed", true
	case "CANCELLED":
		return "cancelled", true
	case "SUCCEEDED":
		outputs, ok := body["output"].([]any)
		if !ok || len(outputs) != 1 {
			return "", false
		}
		value, ok := outputs[0].(string)
		if !ok || !validQuotaVideoOutput(value) {
			return "", false
		}
		return "succeeded", true
	}
	return "", false
}
func quotaVideoPayload(body map[string]any, upstream string) ([]byte, error) {
	copy := make(map[string]any, len(body))
	for k, v := range body {
		copy[k] = v
	}
	copy["model"] = upstream
	return json.Marshal(copy)
}

func validQuotaVideoOutput(value string) bool {
	if len(value) < 8 || len(value) > 8192 || strings.ContainsAny(value, "\\\r\n\x00") {
		return false
	}
	for _, c := range value {
		if c < 32 || c == 127 {
			return false
		}
	}
	parsed, e := url.Parse(value)
	if e != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" || parsed.Opaque != "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil && (!ip.IsGlobalUnicast() || ip.IsPrivate()) {
		return false
	}
	return true
}
func quotaVideoOutputs(raw []byte) []string {
	body, e := jwtJSONObject(raw)
	if e != nil {
		return nil
	}
	values, ok := body["output"].([]any)
	if !ok || len(values) != 1 {
		return nil
	}
	value, ok := values[0].(string)
	if !ok || !validQuotaVideoOutput(value) {
		return nil
	}
	return []string{value}
}
