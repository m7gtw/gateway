package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Bedrock has no embeddings endpoint in the OpenAI format: each model family
// takes its own InvokeModel body. Titan embeds one text per call, Cohere up
// to 96, so an OpenAI input list becomes several calls whose results are put
// back in order. Token usage comes from the X-Amzn-Bedrock-Input-Token-Count
// header, which both families return.

const (
	bedrockEmbedMaxInputs  = 512
	bedrockCohereBatch     = 96
	bedrockTitanParallel   = 8
	bedrockInputTokensHead = "X-Amzn-Bedrock-Input-Token-Count"
)

var bedrockEmbeddingFields = map[string]bool{"model": true, "input": true, "dimensions": true, "encoding_format": true, "user": true, "input_type": true}

type bedrockEmbeddingPlan struct {
	family   string // titan or cohere
	model    string
	inputs   []string
	dims     int
	base64   bool
	inputTyp string
}

// planBedrockEmbeddings validates the OpenAI body before any paid call.
func planBedrockEmbeddings(body map[string]json.RawMessage, model string) (*bedrockEmbeddingPlan, error) {
	for field := range body {
		if !bedrockEmbeddingFields[field] {
			return nil, fmt.Errorf("%s is not supported by Bedrock embeddings", field)
		}
	}
	p := &bedrockEmbeddingPlan{family: config.BedrockEmbeddingFamily(model), model: model}
	if p.family == "" {
		return nil, fmt.Errorf("Bedrock model %s is not a supported embedding family (Titan text, Cohere v3)", model)
	}
	var one string
	if err := json.Unmarshal(body["input"], &one); err == nil {
		p.inputs = []string{one}
	} else if err := json.Unmarshal(body["input"], &p.inputs); err != nil {
		return nil, errors.New("input must be a string or a list of strings; token arrays are not supported by Bedrock")
	}
	if len(p.inputs) == 0 || len(p.inputs) > bedrockEmbedMaxInputs {
		return nil, fmt.Errorf("input must have 1-%d items", bedrockEmbedMaxInputs)
	}
	for _, in := range p.inputs {
		if strings.TrimSpace(in) == "" {
			return nil, errors.New("input items must not be empty")
		}
	}
	if raw, ok := body["dimensions"]; ok {
		// Titan v2 takes dimensions; Cohere v4 takes output_dimension.
		switch {
		case strings.Contains(model, "titan-embed-text-v2"):
			if json.Unmarshal(raw, &p.dims) != nil || (p.dims != 256 && p.dims != 512 && p.dims != 1024) {
				return nil, errors.New("dimensions must be 256, 512 or 1024 for Titan v2")
			}
		case strings.Contains(model, "cohere.embed-v4"):
			if json.Unmarshal(raw, &p.dims) != nil || (p.dims != 256 && p.dims != 512 && p.dims != 1024 && p.dims != 1536) {
				return nil, errors.New("dimensions must be 256, 512, 1024 or 1536 for Cohere v4")
			}
		default:
			return nil, errors.New("dimensions is supported only by Titan Text Embeddings v2 and Cohere Embed v4")
		}
	}
	if raw, ok := body["encoding_format"]; ok {
		var f string
		if json.Unmarshal(raw, &f) != nil || (f != "float" && f != "base64") {
			return nil, errors.New("encoding_format must be float or base64")
		}
		p.base64 = f == "base64"
	}
	p.inputTyp = "search_document"
	if raw, ok := body["input_type"]; ok {
		if p.family != "cohere" {
			return nil, errors.New("input_type is supported only by Cohere embeddings")
		}
		if json.Unmarshal(raw, &p.inputTyp) != nil || !map[string]bool{"search_document": true, "search_query": true, "classification": true, "clustering": true}[p.inputTyp] {
			return nil, errors.New("input_type must be search_document, search_query, classification or clustering")
		}
	}
	return p, nil
}

type bedrockCall func(ctx context.Context, path string, payload []byte) (*http.Response, error)

// run performs the calls and returns an OpenAI embeddings response. The
// first failed call is returned as is, so the client sees the provider's
// status (throttling, access) instead of a partial list.
//
// The meter, when a budget or valuation applies, receives the provider's
// own count: the input token header of every call (embeddingMeter).
func (p *bedrockEmbeddingPlan) run(ctx context.Context, call bedrockCall, alias string, meter *providerMeter) (*http.Response, error) {
	var measured embeddingMeter
	path := "/model/" + url.PathEscape(p.model) + "/invoke"
	vectors := make([][]float64, len(p.inputs))
	var tokens int64
	var mu sync.Mutex
	var failed *http.Response
	var failErr error
	record := func(resp *http.Response, err error) bool {
		mu.Lock()
		defer mu.Unlock()
		if failed != nil || failErr != nil {
			if resp != nil {
				resp.Body.Close()
			}
			return false
		}
		if err != nil {
			failErr = err
			return false
		}
		if resp.StatusCode >= 300 {
			failed = resp
			return false
		}
		n, parseErr := strconv.ParseInt(resp.Header.Get(bedrockInputTokensHead), 10, 64)
		tokens += n
		measured.add(n, parseErr == nil)
		return true
	}
	invoke := func(payload map[string]any) (*http.Response, []byte, bool) {
		raw, _ := json.Marshal(payload)
		resp, err := call(ctx, path, raw)
		if !record(resp, err) {
			return nil, nil, false
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		if err != nil {
			mu.Lock()
			failErr = err
			mu.Unlock()
			return nil, nil, false
		}
		return resp, data, true
	}
	if p.family == "titan" {
		work := make(chan int)
		var wg sync.WaitGroup
		for w := 0; w < min(bedrockTitanParallel, len(p.inputs)); w++ {
			wg.Add(1)
			go func() {
				defer corekit.RecoverWorker(nil, "bedrockTitanEmbeddings")
				defer wg.Done()
				for i := range work {
					payload := map[string]any{"inputText": p.inputs[i]}
					if p.dims > 0 {
						payload["dimensions"] = p.dims
					}
					_, data, ok := invoke(payload)
					if !ok {
						continue
					}
					var out struct {
						Embedding []float64 `json:"embedding"`
					}
					if json.Unmarshal(data, &out) != nil || len(out.Embedding) == 0 {
						mu.Lock()
						failErr = errors.New("invalid Titan embedding response")
						mu.Unlock()
						continue
					}
					vectors[i] = out.Embedding
				}
			}()
		}
		for i := range p.inputs {
			work <- i
		}
		close(work)
		wg.Wait()
	} else {
		for start := 0; start < len(p.inputs); start += bedrockCohereBatch {
			end := min(start+bedrockCohereBatch, len(p.inputs))
			payload := map[string]any{"texts": p.inputs[start:end], "input_type": p.inputTyp, "embedding_types": []string{"float"}}
			if p.dims > 0 {
				payload["output_dimension"] = p.dims
			}
			_, data, ok := invoke(payload)
			if !ok {
				break
			}
			var out struct {
				Embeddings json.RawMessage `json:"embeddings"`
			}
			var batch [][]float64
			if json.Unmarshal(data, &out) == nil {
				// embedding_types makes the response an object keyed by type.
				var typed struct {
					Float [][]float64 `json:"float"`
				}
				if json.Unmarshal(out.Embeddings, &typed) == nil && typed.Float != nil {
					batch = typed.Float
				} else {
					_ = json.Unmarshal(out.Embeddings, &batch)
				}
			}
			if len(batch) != end-start {
				failErr = errors.New("invalid Cohere embedding response")
				break
			}
			copy(vectors[start:end], batch)
		}
	}
	if failErr != nil {
		return nil, failErr
	}
	if failed != nil {
		return failed, nil
	}
	measured.prove(meter)
	return openAIEmbeddings(vectors, p.base64, alias, tokens), nil
}

// openAIEmbeddings renders translated vectors as an OpenAI embeddings
// answer; base64 is the little-endian float32 encoding the OpenAI SDKs decode.
func openAIEmbeddings(vectors [][]float64, asBase64 bool, alias string, tokens int64) *http.Response {
	data := make([]map[string]any, len(vectors))
	for i, v := range vectors {
		var embedding any = v
		if asBase64 {
			buf := make([]byte, 4*len(v))
			for j, f := range v {
				binary.LittleEndian.PutUint32(buf[4*j:], math.Float32bits(float32(f)))
			}
			embedding = base64.StdEncoding.EncodeToString(buf)
		}
		data[i] = map[string]any{"object": "embedding", "index": i, "embedding": embedding}
	}
	out, _ := json.Marshal(map[string]any{"object": "list", "data": data, "model": alias, "usage": map[string]int64{"prompt_tokens": tokens, "total_tokens": tokens}})
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(out)), ContentLength: int64(len(out))}
}
