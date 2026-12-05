package config

import (
	"strings"
	"testing"
)

func TestMCPToolSearchValidation(t *testing.T) {
	five := 5
	negative := -1
	for _, ts := range []MCPToolSearchConfig{
		{Mode: "fuzzy"},
		{Mode: "embedding"},
		{Mode: "lexical", EmbeddingModel: "embed"},
		{MaxResults: 51},
		{MaxQueryChars: 8},
		{MaxEmbeddingInputs: 2000},
		{CacheEntries: &negative},
	} {
		if ts.validate() == nil {
			t.Fatalf("accepted %+v", ts)
		}
	}
	if (MCPToolSearchConfig{Mode: "embedding", EmbeddingModel: "embed", CacheEntries: &five}).Effective().MaxResults != 10 {
		t.Fatal("defaults")
	}
	if ValidMCPToolDescription("line\nbreak") || ValidMCPToolDescription(strings.Repeat("a", 301)) {
		t.Fatal("description bounds")
	}
}
