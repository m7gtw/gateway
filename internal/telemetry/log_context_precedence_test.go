package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// Explicit empty fields are still explicit. Each partial combination must
// suppress only its own contextual ID, including a field bound with With;
// a correlated record must not duplicate an ID.
func TestContextHandlerTypedPartialAndBoundIDPrecedence(t *testing.T) {
	span := SpanContext{RequestID: "context-request", TraceID: "context-trace", SpanID: "context-span"}
	ctx := ContextWithSpan(context.Background(), span)
	names := []string{LogRequestID, LogTraceID, LogSpanID}
	values := []string{span.RequestID, span.TraceID, span.SpanID}
	for explicit := 0; explicit < 8; explicit++ {
		for _, bound := range []bool{false, true} {
			var buf bytes.Buffer
			log := slog.New(NewContextHandler(slog.NewJSONHandler(&buf, nil)))
			var attrs []slog.Attr
			for i, name := range names {
				if explicit&(1<<i) == 0 {
					continue
				}
				// An empty value is intentional and must not be replaced.
				attr := slog.String(name, "")
				if bound {
					log = log.With(attr)
				} else {
					attrs = append(attrs, attr)
				}
			}
			log.LogAttrs(ctx, slog.LevelInfo, "typed", attrs...)
			var got map[string]any
			if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			for i, name := range names {
				want := values[i]
				if explicit&(1<<i) != 0 {
					want = ""
				}
				if got[name] != want || strings.Count(buf.String(), `"`+name+`"`) != 1 {
					t.Fatalf("explicit=%03b bound=%v %s=%v want %q: %s", explicit, bound, name, got[name], want, buf.String())
				}
			}
		}
	}
}
