package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Embeddings on Cohere's native v2 /embed. The body differs from
// OpenAI's (texts, input_type, embedding_types), so the request is
// translated and the vectors come back as an OpenAI answer. Cohere takes up
// to 96 texts per call; a longer input becomes several calls, in order.

const (
	cohereEmbedBatch     = 96
	cohereEmbedMaxInputs = 512
)

var cohereEmbeddingFields = map[string]bool{"model": true, "input": true, "dimensions": true, "encoding_format": true, "user": true, "input_type": true}

type cohereEmbeddingPlan struct {
	model    string
	inputs   []string
	dims     int
	base64   bool
	inputTyp string
}

func planCohereEmbeddings(body map[string]json.RawMessage, model string) (*cohereEmbeddingPlan, error) {
	for field := range body {
		if !cohereEmbeddingFields[field] {
			return nil, fmt.Errorf("%s is not supported by Cohere embeddings", field)
		}
	}
	p := &cohereEmbeddingPlan{model: model, inputTyp: "search_document"}
	var one string
	if err := json.Unmarshal(body["input"], &one); err == nil {
		p.inputs = []string{one}
	} else if err := json.Unmarshal(body["input"], &p.inputs); err != nil {
		return nil, errors.New("input must be a string or a list of strings; token arrays are not supported by Cohere")
	}
	if len(p.inputs) == 0 || len(p.inputs) > cohereEmbedMaxInputs {
		return nil, fmt.Errorf("input must have 1-%d items", cohereEmbedMaxInputs)
	}
	for _, in := range p.inputs {
		if strings.TrimSpace(in) == "" {
			return nil, errors.New("input items must not be empty")
		}
	}
	if raw, ok := body["dimensions"]; ok {
		// Only Embed v4 takes output_dimension.
		if !strings.HasPrefix(model, "embed-v4") || json.Unmarshal(raw, &p.dims) != nil || (p.dims != 256 && p.dims != 512 && p.dims != 1024 && p.dims != 1536) {
			return nil, errors.New("dimensions must be 256, 512, 1024 or 1536, and only Cohere Embed v4 takes it")
		}
	}
	if raw, ok := body["encoding_format"]; ok {
		var f string
		if json.Unmarshal(raw, &f) != nil || (f != "float" && f != "base64") {
			return nil, errors.New("encoding_format must be float or base64")
		}
		p.base64 = f == "base64"
	}
	if raw, ok := body["input_type"]; ok {
		if json.Unmarshal(raw, &p.inputTyp) != nil || !map[string]bool{"search_document": true, "search_query": true, "classification": true, "clustering": true}[p.inputTyp] {
			return nil, errors.New("input_type must be search_document, search_query, classification or clustering")
		}
	}
	return p, nil
}

// run performs the batches; the meter receives every batch's billed input
// tokens (embeddingMeter).
func (p *cohereEmbeddingPlan) run(ctx context.Context, call bedrockCall, alias string, meter *providerMeter) (*http.Response, error) {
	var measured embeddingMeter
	vectors := make([][]float64, 0, len(p.inputs))
	var tokens int64
	for start := 0; start < len(p.inputs); start += cohereEmbedBatch {
		batch := p.inputs[start:min(start+cohereEmbedBatch, len(p.inputs))]
		req := map[string]any{"model": p.model, "texts": batch, "input_type": p.inputTyp, "embedding_types": []string{"float"}}
		if p.dims > 0 {
			req["output_dimension"] = p.dims
		}
		payload, _ := json.Marshal(req)
		resp, err := call(ctx, "/embed", payload)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 300 {
			// The provider's own error reaches the client as it came.
			return resp, nil
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var out struct {
			Embeddings struct {
				Float [][]float64 `json:"float"`
			} `json:"embeddings"`
			Meta struct {
				BilledUnits struct {
					Input int64 `json:"input_tokens"`
				} `json:"billed_units"`
			} `json:"meta"`
		}
		if json.Unmarshal(raw, &out) != nil || len(out.Embeddings.Float) != len(batch) {
			return nil, errors.New("Cohere embed response does not match the input")
		}
		vectors = append(vectors, out.Embeddings.Float...)
		tokens += out.Meta.BilledUnits.Input
		measured.add(cohereBilledInput(raw))
	}
	measured.prove(meter)
	return openAIEmbeddings(vectors, p.base64, alias, tokens), nil
}
