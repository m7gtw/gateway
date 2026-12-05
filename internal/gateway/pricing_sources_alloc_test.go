package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"testing"
)

// Found preset resolution compiling template regexes and copying and
// sorting the whole preset catalog on every request: ~9.6k allocations and
// ~1 MB per call for a custom base URL. These bounds keep it off the hot path.
func TestConnectionPresetStaysCheapOnTheRequestPath(t *testing.T) {
	cases := map[string]config.Provider{
		"custom openai-compatible": {Protocol: "openai", BaseURL: "http://llm.internal:8000/v1"},
		"official openai":          {Protocol: "openai", BaseURL: "https://api.openai.com/v1"},
	}
	for name, p := range cases {
		connectionPreset(p) // warm the template caches
		if allocs := testing.AllocsPerRun(50, func() { connectionPreset(p) }); allocs > 16 {
			t.Errorf("%s: %.0f allocations per call, want at most 16", name, allocs)
		}
	}
}

func BenchmarkConnectionPresetCustomBase(b *testing.B) {
	p := config.Provider{Protocol: "openai", BaseURL: "http://llm.internal:8000/v1"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		connectionPreset(p)
	}
}
