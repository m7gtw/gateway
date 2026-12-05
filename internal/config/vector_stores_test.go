package config

import "testing"

func validVectorConfig() *Config {
	return &Config{
		Features: map[string]bool{"vector_stores": true, "embeddings": true},
		Storage:  Storage{DatabaseURLEnv: "DATABASE_URL"},
		Models:   []Model{{ID: "embed", Capabilities: []string{"embeddings"}}, {ID: "chat"}},
		VectorStores: VectorStoresConfig{Stores: []DeclaredVectorStore{
			{ID: "vs-handbook", Name: "Handbook", Team: "docs", EmbeddingModel: "embed", SharedWith: []string{"support"}},
		}},
	}
}

func TestVectorStoresValidation(t *testing.T) {
	if e := validVectorConfig().ValidateVectorStores(); e != nil {
		t.Fatal(e)
	}
	if l := validVectorConfig().VectorStoreLimits(); l.MaxChunks != 5000 || l.ChunkChars != 1000 || l.MaxStoresPerTeam != 20 {
		t.Fatal("defaults", l)
	}
	for _, test := range []struct {
		name   string
		mutate func(*Config)
	}{
		{"needs-embeddings", func(c *Config) { c.Features["embeddings"] = false }},
		{"stores-without-flag", func(c *Config) { c.Features["vector_stores"] = false }},
		{"generated-id-shape", func(c *Config) { c.VectorStores.Stores[0].ID = "vs_0123" }},
		{"duplicate-id", func(c *Config) { c.VectorStores.Stores = append(c.VectorStores.Stores, c.VectorStores.Stores[0]) }},
		{"chat-model", func(c *Config) { c.VectorStores.Stores[0].EmbeddingModel = "chat" }},
		{"unknown-model", func(c *Config) { c.VectorStores.Stores[0].EmbeddingModel = "ghost" }},
		{"disabled-model", func(c *Config) { c.Models[0].Disabled = true }},
		{"shared-with-owner", func(c *Config) { c.VectorStores.Stores[0].SharedWith = []string{"docs"} }},
		{"bad-team", func(c *Config) { c.VectorStores.Stores[0].Team = "Docs Team" }},
		{"unbounded-chunks", func(c *Config) { c.VectorStores.MaxChunks = 1_000_000 }},
		{"overlap-too-large", func(c *Config) { c.VectorStores.ChunkChars, c.VectorStores.ChunkOverlap = 400, 300 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := validVectorConfig()
			test.mutate(c)
			if e := c.ValidateVectorStores(); e == nil {
				t.Fatal("invalid vector store config accepted")
			}
		})
	}
}

func TestApplicationVectorJointFloorAndDisabledSemantics(t *testing.T) {
	c := validVectorConfig()
	c.VectorStores.ChunkChars = 201
	c.VectorStores.ChunkOverlap = 100
	if c.ValidateVectorStores() == nil {
		t.Fatal("odd half must floor")
	}
	c.VectorStores.ChunkOverlap = 99
	if c.ValidateVectorStores() != nil {
		t.Fatal("below floor")
	}
	c.VectorStores.ChunkChars = 200
	c.VectorStores.ChunkOverlap = 0
	if c.ValidateVectorStores() == nil {
		t.Fatal("raw zero means150, not no overlap")
	}
	c.Features["vector_stores"] = false
	c.VectorStores.Stores = nil
	if c.ValidateVectorStores() != nil {
		t.Fatal("latent scalar validation changed")
	}
}
