package gateway

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestPromptRetentionPrivateConfigClonedAndNotSerialized(t *testing.T) {
	c := fixture(t).config.Load()
	c.Prompts = []config.PromptDefinition{{ID: "private-template", Team: "platform", Messages: []config.PromptMessage{{Role: "user", Content: "PRIVATE_BODY {{name}}"}}, Variables: map[string]config.PromptVariable{"name": {Enum: []string{"PRIVATE_ENUM"}}}}}
	c.MetadataRetention = config.MetadataRetentionConfig{Revision: 7, RetainDays: 0, BatchSize: 250, Interval: "10m"}
	clone, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(clone.Prompts, c.Prompts) || clone.MetadataRetention != c.MetadataRetention {
		t.Fatal("private config lost on clone")
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"private-template", "PRIVATE_BODY", "PRIVATE_ENUM"} {
		if strings.Contains(string(raw), marker) {
			t.Fatalf("private configuration serialized: %s", marker)
		}
	}
	clone.Prompts[0].Messages[0].Content = "changed"
	variable := clone.Prompts[0].Variables["name"]
	variable.Enum[0] = "changed"
	clone.Prompts[0].Variables["name"] = variable
	clone.MetadataRetention.RetainDays = 7
	if c.Prompts[0].Messages[0].Content != "PRIVATE_BODY {{name}}" || c.Prompts[0].Variables["name"].Enum[0] != "PRIVATE_ENUM" || c.MetadataRetention.RetainDays != 0 {
		t.Fatal("cloned state aliased live config")
	}
}

func TestPromptRetentionPrivateConfigSurvivesControlRefreshPostgres(t *testing.T) {
	f := newRotationFixture(t)
	f.server.base.Prompts = []config.PromptDefinition{managedPrompt()}
	f.server.base.MetadataRetention = config.MetadataRetentionConfig{Revision: 3, RetainDays: 0, BatchSize: 250, Interval: "10m"}
	for range 2 {
		f.server.config.Store(f.server.base) // Force a refresh after this test changes the immutable boot fixture.
		if err := f.server.RefreshControl(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := f.server.config.Load()
		if !reflect.DeepEqual(got.Prompts, f.server.base.Prompts) || got.MetadataRetention != f.server.base.MetadataRetention {
			t.Fatal("refresh discarded private prompt/retention base")
		}
	}
}
