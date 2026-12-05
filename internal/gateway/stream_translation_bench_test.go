package gateway

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
)

// The benchmarks of the translated stream path, one per hot spot of
// the profile, over the 18-event answers of benchmarkStreams: the
// upstream decoder with and without its provider meter, the meter alone,
// and each ingress encoder over the canonical stream of the realistic
// harness (16 content chunks, the finishing chunk, usage and [DONE]).

var benchDialects = map[string]string{"anthropic": "messages", "gemini": "generate_content", "responses": "responses"}

func benchUpstream(b *testing.B, dialect string) []byte {
	s, ok := benchmarkStreams()[benchDialects[dialect]]
	if !ok {
		b.Fatalf("no stream for %s", dialect)
	}
	return []byte(s.stream)
}

func BenchmarkTranslateStream(b *testing.B) {
	for _, dialect := range []string{"anthropic", "gemini", "responses"} {
		data := benchUpstream(b, dialect)
		b.Run(dialect, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				meter := &providerMeter{pinned: "m"}
				var err error
				src := bytes.NewReader(data)
				switch dialect {
				case "anthropic":
					err = translateAnthropicStream(src, io.Discard, "m", true, meter)
				case "gemini":
					err = translateGeminiStream(src, io.Discard, "m", true, meter)
				case "responses":
					err = translateResponsesStream(src, io.Discard, "m", true, meter)
				}
				if err != nil {
					b.Fatal(err)
				}
				if _, _, ok := meter.result(); !ok {
					b.Fatal("not proven")
				}
			}
		})
	}
}

func benchEvents(data []byte) [][]byte {
	var events [][]byte
	for _, line := range strings.Split(string(data), "\n") {
		if payload, ok := strings.CutPrefix(line, "data:"); ok {
			events = append(events, []byte(strings.TrimSpace(payload)))
		}
	}
	return events
}

func BenchmarkProviderStreamMeter(b *testing.B) {
	for _, dialect := range []string{"anthropic", "gemini", "responses"} {
		events := benchEvents(benchUpstream(b, dialect))
		b.Run(dialect, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				meter := &providerMeter{pinned: "m"}
				switch dialect {
				case "anthropic":
					var m anthropicStreamMeter
					for _, e := range events {
						m.event(e)
					}
					m.prove(meter)
				case "gemini":
					var m geminiMeter
					for _, e := range events {
						m.chunk(e)
					}
					m.prove(meter)
				case "responses":
					var m responsesStreamMeter
					for _, e := range events {
						m.event(e)
					}
					m.prove(meter)
				}
				if _, _, ok := meter.result(); !ok {
					b.Fatal("not proven")
				}
			}
		})
	}
}

// discardResponseWriter is a ResponseWriter that keeps nothing.
type discardResponseWriter struct{ header http.Header }

func (d *discardResponseWriter) Header() http.Header         { return d.header }
func (d *discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (d *discardResponseWriter) WriteHeader(int)             {}

func BenchmarkIngressEncoder(b *testing.B) {
	canonical := []byte(goldenChat(`"model":"m",`, goldenContent(16), "stop", goldenUsage))
	for _, ingress := range []string{"messages", "responses", "generate_content"} {
		b.Run(ingress, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(canonical)))
			for b.Loop() {
				var codec ingressCodec
				switch ingress {
				case "messages":
					codec = &messagesCodec{model: "m"}
				case "responses":
					codec = newResponsesCodec("m", nil)
				case "generate_content":
					codec = &geminiCodec{model: "m"}
				}
				tw := newTranslationWriter(&discardResponseWriter{header: http.Header{}}, codec)
				tw.streaming = true
				tw.WriteHeader(200)
				// The relay writes what each upstream read returned: one
				// event per write at the realistic pace.
				rest := canonical
				for len(rest) > 0 {
					i := bytes.Index(rest, []byte("\n\n"))
					if _, err := tw.Write(rest[:i+2]); err != nil {
						b.Fatal(err)
					}
					rest = rest[i+2:]
				}
				tw.finish()
				if !tw.ended {
					b.Fatal("not ended")
				}
			}
		})
	}
}
