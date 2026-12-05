package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Provider batch results. A result file is read as a stream, one
// line at a time, and each line's result is handed to emit as soon as it is
// parsed: memory holds one line (at most batchResultLineLimit) and the
// replays in flight, never the file, so a result file of any size is
// collected.

// batchResultLineLimit bounds one line of a result file.
const batchResultLineLimit = 64 << 20

// lineEmitter receives one line's result; an error stops the stream.
type lineEmitter func(line int, res *providerLineResult) error

// streamLines reads JSON Lines from r, one line at a time.
func streamLines(r io.Reader, each func([]byte) error) error {
	reader := bufio.NewReaderSize(r, 64<<10)
	var long []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(long)+len(chunk) > batchResultLineLimit {
				return errors.New("a provider batch result line is longer than 64 MiB")
			}
			long = append(long, chunk...)
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		line := chunk
		if len(long) > 0 {
			line = append(long, chunk...)
			long = nil
		}
		if text := bytes.TrimSpace(line); len(text) > 0 {
			if e := each(text); e != nil {
				return e
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

// batchStream sends a control call under the provider's base URL and
// streams a 200 answer's lines; another status is returned unread.
func (s *Server) batchStream(ctx context.Context, p *config.Provider, path string, each func([]byte) error) (int, error) {
	resp, err := s.forwardMethod(ctx, http.MethodGet, p, path, "", nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return resp.StatusCode, nil
	}
	return resp.StatusCode, streamLines(resp.Body, each)
}

// batchAbsoluteStream is batchStream for an absolute URL of the provider's
// batch service, signed by sign.
func (s *Server) batchAbsoluteStream(ctx context.Context, p *config.Provider, rawURL string, sign func(*http.Request) error, each func([]byte) error) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil) // #nosec G704 -- operator-configured provider batch origin
	if err != nil {
		return 0, err
	}
	if err := sign(req); err != nil {
		return 0, err
	}
	client, release, err := s.providerNetworkClient(ctx, p)
	if err != nil {
		return 0, err
	}
	defer release()
	copied := *client
	copied.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := copied.Do(req) // #nosec G704 -- operator-configured provider batch origin
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return resp.StatusCode, nil
	}
	return resp.StatusCode, streamLines(resp.Body, each)
}

func (openAIBatches) results(ctx context.Context, s *Server, p *config.Provider, b store.Batch, _ []store.StagedBatchItem, emit lineEmitter) error {
	var meta struct {
		Output string `json:"output_file_id"`
		Errors string `json:"error_file_id"`
	}
	_ = json.Unmarshal(b.ProviderMeta, &meta)
	for _, id := range []string{meta.Output, meta.Errors} {
		if id == "" {
			continue
		}
		status, err := s.batchStream(ctx, p, "/files/"+url.PathEscape(id)+"/content", func(line []byte) error {
			var entry struct {
				CustomID string `json:"custom_id"`
				Response *struct {
					StatusCode int             `json:"status_code"`
					Body       json.RawMessage `json:"body"`
				} `json:"response"`
				Error *struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(line, &entry) != nil {
				return errors.New("result line unreadable")
			}
			n, ok := lineOfKey(entry.CustomID)
			if !ok {
				return nil
			}
			switch {
			case entry.Response != nil && entry.Response.StatusCode > 0:
				return emit(n, &providerLineResult{kind: "result", status: entry.Response.StatusCode, body: entry.Response.Body})
			case entry.Error != nil && entry.Error.Code == "batch_expired":
				return emit(n, &providerLineResult{kind: "expired"})
			case entry.Error != nil && entry.Error.Code == "batch_cancelled":
				return emit(n, &providerLineResult{kind: "canceled"})
			case entry.Error != nil:
				body, _ := json.Marshal(map[string]any{"error": map[string]string{"code": entry.Error.Code, "message": entry.Error.Message, "type": "invalid_request_error"}})
				return emit(n, &providerLineResult{kind: "result", status: 400, body: body})
			}
			return nil
		})
		if err != nil {
			return err
		}
		if status != 200 {
			return fmt.Errorf("result file answered %d", status)
		}
	}
	return nil
}

func (anthropicBatches) results(ctx context.Context, s *Server, p *config.Provider, b store.Batch, _ []store.StagedBatchItem, emit lineEmitter) error {
	status, err := s.batchStream(ctx, p, "/messages/batches/"+url.PathEscape(b.ProviderBatchID)+"/results", func(line []byte) error {
		var entry struct {
			CustomID string `json:"custom_id"`
			Result   struct {
				Type    string          `json:"type"`
				Message json.RawMessage `json:"message"`
				Error   json.RawMessage `json:"error"`
			} `json:"result"`
		}
		if json.Unmarshal(line, &entry) != nil {
			return errors.New("result line unreadable")
		}
		n, ok := lineOfKey(entry.CustomID)
		if !ok {
			return nil
		}
		switch entry.Result.Type {
		case "succeeded":
			return emit(n, &providerLineResult{kind: "result", status: 200, body: entry.Result.Message})
		case "errored":
			var e struct {
				Error struct {
					Type string `json:"type"`
				} `json:"error"`
			}
			_ = json.Unmarshal(entry.Result.Error, &e)
			code := anthropicErrorStatus[e.Error.Type]
			if code == 0 {
				code = 500
			}
			return emit(n, &providerLineResult{kind: "result", status: code, body: entry.Result.Error})
		case "canceled":
			return emit(n, &providerLineResult{kind: "canceled"})
		case "expired":
			return emit(n, &providerLineResult{kind: "expired"})
		}
		return nil
	})
	if err != nil {
		return err
	}
	if status != 200 {
		return fmt.Errorf("message batch results answered %d", status)
	}
	return nil
}

// results of a Gemini API batch come inline in the batch object, bounded
// by the 20 MB of inline requests the batch took.
func (g geminiBatches) results(ctx context.Context, s *Server, p *config.Provider, b store.Batch, lines []store.StagedBatchItem, emit lineEmitter) error {
	doc, err := g.get(ctx, s, p, b)
	if err != nil {
		return err
	}
	responses := inlinedResponses(doc)
	// Without keys the results come in request order, which pairs them
	// with the lines only while every line is still pending.
	positional := len(responses) == len(lines)
	for i, raw := range responses {
		entry, _ := raw.(map[string]any)
		if entry == nil {
			continue
		}
		n := 0
		if meta, ok := entry["metadata"].(map[string]any); ok {
			key, _ := meta["key"].(string)
			n, _ = lineOfKey(key)
		}
		if n == 0 && positional {
			// Without the key, the results come in request order.
			n = lines[i].Line
		}
		if n == 0 {
			continue
		}
		if err := emit(n, geminiLineResult(entry["response"], entry["error"])); err != nil {
			return err
		}
	}
	return nil
}

func (vertexBatches) results(ctx context.Context, s *Server, p *config.Provider, b store.Batch, lines []store.StagedBatchItem, emit lineEmitter) error {
	var meta struct {
		Directory string `json:"output_directory"`
	}
	_ = json.Unmarshal(b.ProviderMeta, &meta)
	if meta.Directory == "" {
		outBucket, outPrefix := splitStorageURI(p.Batch.OutputURI)
		meta.Directory = "gs://" + outBucket + "/" + joinKey(outPrefix, b.ID)
	}
	bucket, prefix := splitStorageURI(meta.Directory)
	storage := storageEndpoint(p, "https://storage.googleapis.com")
	status, raw, err := s.batchAbsolute(ctx, p, http.MethodGet, storage+"/storage/v1/b/"+url.PathEscape(bucket)+"/o?prefix="+url.QueryEscape(prefix+"/"), "", nil, s.signAsProvider(ctx, p, nil), 16<<20)
	if err != nil {
		return err
	}
	if status != 200 {
		return fmt.Errorf("result listing answered %d", status)
	}
	var listing struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	if json.Unmarshal(raw, &listing) != nil {
		return errors.New("result listing unreadable")
	}
	// Without the key, identical requests take the identical lines in turn.
	byRequest := map[string][]int{}
	for _, it := range lines {
		key := batchCanonicalJSON(it.Wire)
		byRequest[key] = append(byRequest[key], it.Line)
	}
	for _, item := range listing.Items {
		if !strings.HasSuffix(item.Name, ".jsonl") {
			continue
		}
		status, err := s.batchAbsoluteStream(ctx, p, storage+"/storage/v1/b/"+url.PathEscape(bucket)+"/o/"+url.PathEscape(item.Name)+"?alt=media", s.signAsProvider(ctx, p, nil), func(line []byte) error {
			// A Gemini line is {key, request, response, status}; a partner
			// model line (X15, measured 2026-11-29 on
			// openai/gpt-oss-120b-maas) is {custom_id, response, error, id},
			// with the Chat Completions answer in response and "" as the
			// error of a line that succeeded.
			var entry struct {
				Key      string          `json:"key"`
				CustomID string          `json:"custom_id"`
				Request  json.RawMessage `json:"request"`
				Response json.RawMessage `json:"response"`
				Status   any             `json:"status"`
				Error    any             `json:"error"`
			}
			if json.Unmarshal(line, &entry) != nil {
				return errors.New("result line unreadable")
			}
			n, ok := lineOfKey(entry.Key)
			if !ok {
				n, ok = lineOfKey(entry.CustomID)
			}
			if !ok {
				key := batchCanonicalJSON(entry.Request)
				if candidates := byRequest[key]; len(candidates) > 0 {
					n, byRequest[key] = candidates[0], candidates[1:]
				}
			}
			if n == 0 {
				return nil
			}
			failure := entry.Status
			if failure == nil || failure == "" {
				failure = entry.Error
			}
			failed := failure != nil && failure != ""
			if !failed && len(entry.Response) > 0 && batchCanonicalJSON(entry.Response) != "{}" && batchCanonicalJSON(entry.Response) != "null" {
				return emit(n, &providerLineResult{kind: "result", status: 200, body: entry.Response})
			}
			if e, isObject := failure.(map[string]any); isObject {
				return emit(n, geminiLineResult(nil, e))
			}
			return emit(n, geminiLineResult(nil, map[string]any{"message": fmt.Sprint(failure)}))
		})
		if err != nil {
			return err
		}
		if status != 200 {
			return fmt.Errorf("result file answered %d", status)
		}
	}
	return nil
}

func (bedrockBatches) results(ctx context.Context, s *Server, p *config.Provider, b store.Batch, _ []store.StagedBatchItem, emit lineEmitter) error {
	outBucket, outPrefix := splitStorageURI(p.Batch.OutputURI)
	prefix := joinKey(outPrefix, b.ID) + "/"
	listURL := s3Endpoint(p) + "/" + url.PathEscape(outBucket) + "?list-type=2&prefix=" + url.QueryEscape(prefix)
	status, raw, err := s.batchAbsolute(ctx, p, http.MethodGet, listURL, "", nil, s.signS3(ctx, p, nil), 16<<20)
	if err != nil {
		return err
	}
	if status != 200 {
		return fmt.Errorf("result listing answered %d", status)
	}
	var listing s3Listing
	if xml.Unmarshal(raw, &listing) != nil {
		return errors.New("result listing unreadable")
	}
	keys := []string{}
	for _, c := range listing.Contents {
		if strings.HasSuffix(c.Key, ".jsonl.out") {
			keys = append(keys, c.Key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		status, err := s.batchAbsoluteStream(ctx, p, s3ObjectURL(p, outBucket, key), s.signS3(ctx, p, nil), func(line []byte) error {
			var entry struct {
				RecordID    string          `json:"recordId"`
				ModelOutput json.RawMessage `json:"modelOutput"`
				Error       *struct {
					Code    any    `json:"errorCode"`
					Message string `json:"errorMessage"`
				} `json:"error"`
			}
			if json.Unmarshal(line, &entry) != nil {
				return errors.New("result line unreadable")
			}
			n, ok := lineOfKey(entry.RecordID)
			if !ok {
				return nil
			}
			if entry.Error == nil && len(entry.ModelOutput) > 0 {
				return emit(n, &providerLineResult{kind: "result", status: 200, body: entry.ModelOutput})
			}
			code := 500
			if entry.Error != nil {
				switch v := entry.Error.Code.(type) {
				case float64:
					code = int(v)
				case string:
					if n, err := strconv.Atoi(v); err == nil {
						code = n
					}
				}
				if code < 400 || code > 599 {
					code = 500
				}
			}
			msg := "the batch record failed"
			if entry.Error != nil && entry.Error.Message != "" {
				msg = entry.Error.Message
			}
			body, _ := json.Marshal(map[string]string{"message": msg})
			return emit(n, &providerLineResult{kind: "result", status: code, body: body})
		})
		if err != nil {
			return err
		}
		if status != 200 {
			return fmt.Errorf("result file answered %d", status)
		}
	}
	return nil
}
