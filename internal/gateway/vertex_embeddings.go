package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Vertex AI embeds text with :predict on the publisher model (text-embedding-*,
// gemini-embedding-*), in its own body: instances of {content, task_type}
// and predictions of {embeddings: {values, statistics.token_count}}. An
// OpenAI input list becomes batches of at most vertexEmbedBatch instances,
// sent one after the other so the first failure stops before paying more.
// Vertex documents that a gemini-embedding-* request holds a single input
// text, so those models get one instance per call.

const (
	vertexEmbedMaxInputs = 2048
	vertexEmbedBatch     = 250
)

var vertexEmbeddingFields = map[string]bool{"model": true, "input": true, "dimensions": true, "encoding_format": true, "user": true, "input_type": true}

// The task types Vertex documents; input_type passes one through, so a
// retrieval index can embed queries and documents differently.
var vertexTaskTypes = map[string]bool{"RETRIEVAL_QUERY": true, "RETRIEVAL_DOCUMENT": true, "SEMANTIC_SIMILARITY": true, "CLASSIFICATION": true,
	"CLUSTERING": true, "QUESTION_ANSWERING": true, "FACT_VERIFICATION": true, "CODE_RETRIEVAL_QUERY": true}

// vertexSingleInputModel reports whether a Vertex embedding model accepts
// only one instance per :predict request.
func vertexSingleInputModel(model string) bool {
	return strings.HasPrefix(model, "gemini-embedding")
}

type vertexEmbeddingPlan struct {
	model  string
	inputs []string
	dims   int
	base64 bool
	task   string
}

// planVertexEmbeddings validates the OpenAI body before any paid call.
func planVertexEmbeddings(body map[string]json.RawMessage, model string) (*vertexEmbeddingPlan, error) {
	for field := range body {
		if !vertexEmbeddingFields[field] {
			return nil, fmt.Errorf("%s is not supported by Vertex AI embeddings", field)
		}
	}
	p := &vertexEmbeddingPlan{model: model}
	var one string
	if err := json.Unmarshal(body["input"], &one); err == nil {
		p.inputs = []string{one}
	} else if err := json.Unmarshal(body["input"], &p.inputs); err != nil {
		return nil, errors.New("input must be a string or a list of strings; token arrays are not supported by Vertex AI")
	}
	if len(p.inputs) == 0 || len(p.inputs) > vertexEmbedMaxInputs {
		return nil, fmt.Errorf("input must have 1-%d items", vertexEmbedMaxInputs)
	}
	for _, in := range p.inputs {
		if strings.TrimSpace(in) == "" {
			return nil, errors.New("input items must not be empty")
		}
	}
	if raw, ok := body["dimensions"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &p.dims) != nil || p.dims < 1 || p.dims > 3072 {
			return nil, errors.New("dimensions must be an integer between 1 and 3072")
		}
	}
	if raw, ok := body["encoding_format"]; ok && string(raw) != "null" {
		var f string
		if json.Unmarshal(raw, &f) != nil || (f != "float" && f != "base64") {
			return nil, errors.New("encoding_format must be float or base64")
		}
		p.base64 = f == "base64"
	}
	if raw, ok := body["input_type"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &p.task) != nil || !vertexTaskTypes[p.task] {
			return nil, errors.New("input_type must be a Vertex AI task type such as RETRIEVAL_QUERY or RETRIEVAL_DOCUMENT")
		}
	}
	return p, nil
}

// run performs the batches and returns an OpenAI embeddings response. A
// failed batch is returned as the provider sent it, never a partial list.
//
// The meter receives the token count each prediction's statistics report
// (embeddingMeter); a prediction the provider truncated proves nothing.
func (p *vertexEmbeddingPlan) run(ctx context.Context, call bedrockCall, alias string, meter *providerMeter) (*http.Response, error) {
	var measured embeddingMeter
	path := "/models/" + url.PathEscape(p.model) + ":predict"
	vectors := make([][]float64, 0, len(p.inputs))
	var tokens int64
	batch := vertexEmbedBatch
	if vertexSingleInputModel(p.model) {
		batch = 1
	}
	for start := 0; start < len(p.inputs); start += batch {
		end := min(start+batch, len(p.inputs))
		instances := make([]map[string]string, 0, end-start)
		for _, in := range p.inputs[start:end] {
			instance := map[string]string{"content": in}
			if p.task != "" {
				instance["task_type"] = p.task
			}
			instances = append(instances, instance)
		}
		// autoTruncate defaults to true on Vertex: an input over the model
		// limit would be embedded cut short without any sign. OpenAI refuses
		// it, and so does the gateway.
		params := map[string]any{"autoTruncate": false}
		if p.dims > 0 {
			params["outputDimensionality"] = p.dims
		}
		payload, _ := json.Marshal(map[string]any{"instances": instances, "parameters": params})
		resp, err := call(ctx, path, payload)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 300 {
			return resp, nil
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var out struct {
			Predictions []struct {
				Embeddings struct {
					Values     []float64 `json:"values"`
					Statistics struct {
						TokenCount *float64 `json:"token_count"`
						Truncated  bool     `json:"truncated"`
					} `json:"statistics"`
				} `json:"embeddings"`
			} `json:"predictions"`
		}
		if json.Unmarshal(data, &out) != nil || len(out.Predictions) != end-start {
			return nil, errors.New("invalid Vertex AI embedding response")
		}
		for _, prediction := range out.Predictions {
			if len(prediction.Embeddings.Values) == 0 {
				return nil, errors.New("invalid Vertex AI embedding response")
			}
			vectors = append(vectors, prediction.Embeddings.Values)
			stats := prediction.Embeddings.Statistics
			count := float64(-1)
			if stats.TokenCount != nil {
				count = *stats.TokenCount
			}
			tokens += int64(max(count, 0))
			measured.add(int64(count), count >= 0 && count == float64(int64(count)) && !stats.Truncated)
		}
	}
	measured.prove(meter)
	return openAIEmbeddings(vectors, p.base64, alias, tokens), nil
}
