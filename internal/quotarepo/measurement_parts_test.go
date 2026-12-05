package quotarepo

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// A measurement proof keeps every part of what it measured, so a
// settlement from the proof prices exactly what the request path priced;
// a proof without parts keeps the bytes (and checksum) it had before.
func TestMeasurementProofKeepsModelParts(t *testing.T) {
	measured := config.QuotaTokens{Input: 200, Output: 10, CacheRead: 50, ServiceTier: "priority", Parts: &config.QuotaModelParts{List: []config.QuotaModelPart{
		{Kind: "advisor", Model: "advisor-model", Tokens: config.QuotaTokens{Input: 90, Output: 9, CacheRead: 20, CacheWrite: 10, CacheWrite1h: 5, ServiceTier: "priority"}},
		{Kind: "image_generation", Model: "image-model", Tokens: config.QuotaTokens{Input: 70, Output: 60, Media: config.QuotaMediaTokens{InputImage: 30, OutputImage: 50, InputAudio: 1, InputVideo: 2, OutputAudio: 3}}},
	}}}
	m := QuotaMeasurement{InputTokens: measured.Input, OutputTokens: measured.Output, CacheReadTokens: measured.CacheRead, ServiceTier: measured.ServiceTier, ModelParts: MeasurementParts(measured)}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var back QuotaMeasurement
	if err = json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.Tokens(); !reflect.DeepEqual(got, measured) {
		t.Fatalf("round trip\n got %+v %+v\nwant %+v %+v", got, got.Parts, measured, measured.Parts)
	}
	plain, _ := json.Marshal(QuotaMeasurement{ID: "x", InputTokens: 1, OutputTokens: 2, ModelParts: MeasurementParts(config.QuotaTokens{Input: 1, Output: 2})})
	if string(plain) != `{"id":"x","provider_id":"","upstream_model":"","connection":"","input_tokens":1,"output_tokens":2}` {
		t.Fatalf("a proof without parts changed its bytes: %s", plain)
	}
	if (QuotaMeasurement{}).Tokens().Parts != nil {
		t.Fatal("a proof without parts reads back with parts")
	}
}
