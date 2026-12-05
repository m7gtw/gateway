package gateway

import (
	"strings"
	"testing"
)

func BenchmarkAnswerSkeleton(b *testing.B) {
	for name, in := range map[string]string{
		"chat 1 KiB":       `{"id":"c","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"` + strings.Repeat("lorem ipsum ", 80) + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`,
		"chat 1 MiB":       `{"id":"c","choices":[{"index":0,"message":{"role":"assistant","content":"` + strings.Repeat("lorem ipsum ", 1<<20/12) + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9}}`,
		"embeddings 1 MiB": `{"data":[{"embedding":[` + strings.Repeat("-0.0123456,", 1<<20/11) + `0.5]}],"usage":{"prompt_tokens":9}}`,
	} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(in)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				c := &usageCapture{}
				for rest := []byte(in); len(rest) > 0; {
					n := min(len(rest), 32<<10)
					_, _ = c.Write(rest[:n])
					rest = rest[n:]
				}
			}
		})
	}
}
