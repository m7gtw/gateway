package telemetry

import (
	"bytes"
	"testing"
)

func TestGenAIAttributesAreBoundedAndOmitUnknowns(t *testing.T) {
	zero, in := int64(0), int64(12)
	g := &GenAI{Operation: "chat", ProviderName: "openai", RequestModel: "gpt x", ResponseModel: "gpt-x", FinishReasons: []string{"stop", "bad reason", "length"},
		InputTokens: &in, OutputTokens: &zero, ConversationID: "conv\x01", ServerAddress: "api.openai.com", ServerPort: 443, ErrorType: "429"}
	got := map[string]anyValue{}
	for _, a := range g.attributes() {
		got[a.Key] = a.Value
	}
	if _, ok := got["gen_ai.request.model"]; ok {
		t.Error("a model with a space is not an identifier")
	}
	if _, ok := got["gen_ai.conversation.id"]; ok {
		t.Error("control characters are never exported")
	}
	if v := got["gen_ai.usage.output_tokens"]; v.IntValue != "0" {
		t.Errorf("a reported zero stays zero: %+v", v)
	}
	if _, ok := got["gen_ai.usage.cache_read.input_tokens"]; ok {
		t.Error("unreported counters stay absent")
	}
	reasons := got["gen_ai.response.finish_reasons"].ArrayValue
	if reasons == nil || len(reasons.Values) != 2 || reasons.Values[0].StringValue != "stop" || reasons.Values[1].StringValue != "length" {
		t.Errorf("finish reasons = %+v", reasons)
	}
	if got["server.port"].IntValue != "443" || got["error.type"].StringValue != "429" {
		t.Errorf("server/error = %+v %+v", got["server.port"], got["error.type"])
	}
}

func TestProtobufEncodesStringArrays(t *testing.T) {
	var b protoBuffer
	b.anyValue(anyValue{ArrayValue: &arrayValue{Values: []anyValue{{StringValue: "stop"}}}})
	// AnyValue.array_value (5, bytes) > ArrayValue.values (1, bytes) > AnyValue.string_value (1, bytes) "stop".
	want := []byte{5<<3 | 2, 8, 1<<3 | 2, 6, 1<<3 | 2, 4, 's', 't', 'o', 'p'}
	if !bytes.Equal(b, want) {
		t.Fatalf("encoded % x, want % x", []byte(b), want)
	}
}
