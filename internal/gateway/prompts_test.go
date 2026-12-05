package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func managedPrompt() config.PromptDefinition {
	return config.PromptDefinition{ID: "support", Team: "platform", Name: "Support", SchemaProfile: config.PromptSchemaProfile, Messages: []config.PromptMessage{{Role: "system", Content: "PRIVATE_TEMPLATE_MARKER: hello {{name}}"}}, Variables: map[string]config.PromptVariable{"name": {Required: true, MaxLength: 100}}}
}

func TestPromptVersionsPublishRevertOwnershipAndPrivacyPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	p := managedPrompt()
	base := store.PromptBase{}
	if err := db.EnsureDeclaredTeams(ctx, []config.Key{{Team: "platform"}, {Team: "foreign"}}); err != nil {
		t.Fatal(err)
	}
	state, err := db.SavePrompt(ctx, p, 0, base, "prompt-save")
	if err != nil {
		t.Fatal(err)
	}
	if state.Version != 1 || state.CurrentRevision != 1 || state.PublishedRevision != nil {
		t.Fatalf("initial=%+v", state)
	}
	if _, _, err := db.RenderPublishedPrompt(ctx, p.ID, "", 1, base, map[string]string{"name": "x"}); !errors.Is(err, store.ErrPromptDisabled) {
		t.Fatalf("unpublished render=%v", err)
	}
	state, err = db.PublishPrompt(ctx, p.ID, "", 1, 1, base, "prompt-publish")
	if err != nil || state.Version != 2 {
		t.Fatalf("publish=%+v %v", state, err)
	}
	rev, messages, err := db.RenderPublishedPrompt(ctx, p.ID, "", 2, base, map[string]string{"name": "{{name}} runtime-private"})
	if err != nil || rev.Revision != 1 || messages[0].Content != "PRIVATE_TEMPLATE_MARKER: hello {{name}} runtime-private" {
		t.Fatalf("render=%+v %v", messages, err)
	}
	p.Messages[0].Content = "new {{name}}"
	state, err = db.SavePrompt(ctx, p, 2, base, "prompt-draft")
	if err != nil {
		t.Fatal(err)
	}
	_, messages, err = db.RenderPublishedPrompt(ctx, p.ID, "", state.Version, base, map[string]string{"name": "world"})
	if err != nil || !strings.HasPrefix(messages[0].Content, "PRIVATE_TEMPLATE_MARKER") {
		t.Fatal("draft was implicitly published")
	}
	if _, err := db.PublishPrompt(ctx, p.ID, "", 2, 2, base, "stale"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale publish=%v", err)
	}
	state, err = db.PublishPrompt(ctx, p.ID, "", 3, 2, base, "prompt-publish-new")
	if err != nil {
		t.Fatal(err)
	}
	state, err = db.RevertPrompt(ctx, p.ID, "", state.Version, base, "prompt-delete")
	if err != nil || !state.Deleted || state.PublishedRevision != nil {
		t.Fatalf("tombstone=%+v %v", state, err)
	}
	p.Team = "foreign"
	if _, err := db.SavePrompt(ctx, p, state.Version, base, "owner-change"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("owner was reassigned=%v", err)
	}
	p.Team = "platform"
	state, err = db.SavePrompt(ctx, p, state.Version, base, "prompt-restore")
	if err != nil || state.Deleted || state.PublishedRevision != nil {
		t.Fatalf("restore=%+v %v", state, err)
	}
	history, err := db.PromptVersions(ctx, p.ID, "")
	if err != nil || len(history) != 3 {
		t.Fatalf("history=%+v %v", history, err)
	}
	_, old, err := db.PromptDetail(ctx, p.ID, "", 1)
	if err != nil || !strings.Contains(old.Prompt.Messages[0].Content, "PRIVATE_TEMPLATE_MARKER") {
		t.Fatal("history was rewritten")
	}
	digest := sha256.Sum256([]byte("prompt-viewer-synthetic"))
	user, err := db.CreateConsoleUser(ctx, "Prompt viewer", "viewer", nil, digest[:], "test", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.PromptInventory(store.WithAuditActor(ctx, user.ID)); !errors.Is(err, store.ErrTeamForbidden) {
		t.Fatalf("viewer read templates=%v", err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var audit string
	if err := conn.QueryRow(ctx, `SELECT coalesce(string_agg(action||target_id||actor||request_id,','),'') FROM gateway_control_audit WHERE action LIKE 'prompt.%'`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(audit, "prompt.publish") || strings.Contains(audit, "PRIVATE_TEMPLATE_MARKER") || strings.Contains(audit, "runtime-private") {
		t.Fatalf("audit contains content or misses action: %q", audit)
	}
}

func TestPromptYAMLBaseFingerprintAndExplicitPublicationPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	if err := db.EnsureDeclaredTeams(ctx, []config.Key{{Team: "platform"}}); err != nil {
		t.Fatal(err)
	}
	p := managedPrompt()
	hash, _ := config.PromptFingerprint(p)
	base := store.PromptBase{Definition: &p, Fingerprint: hash, Declared: []store.PromptRef{{Team: p.Team, ID: p.ID}}}
	state, err := db.PublishPrompt(ctx, p.ID, "", 0, 0, base, "publish-yaml")
	if err != nil || state.Version != 1 || state.CurrentRevision != 1 || state.Override {
		t.Fatalf("materialized YAML=%+v %v", state, err)
	}
	changed := p
	changed.Messages = append([]config.PromptMessage(nil), p.Messages...)
	changed.Messages[0].Content = "new YAML {{name}}"
	newHash, _ := config.PromptFingerprint(changed)
	newBase := store.PromptBase{Definition: &changed, Fingerprint: newHash, Declared: base.Declared}
	if _, _, err := db.RenderPublishedPrompt(ctx, p.ID, "", state.Version, newBase, map[string]string{"name": "hello"}); !errors.Is(err, store.ErrPromptBaseChanged) {
		t.Fatalf("old base implicitly rendered=%v", err)
	}
	state, err = db.SavePrompt(ctx, changed, state.Version, newBase, "ack-new-base")
	if err != nil || state.PublishedRevision != nil {
		t.Fatalf("changed base published itself=%+v %v", state, err)
	}
	if _, err := db.PublishPrompt(ctx, p.ID, "", state.Version, 1, newBase, "old-revision"); !errors.Is(err, store.ErrPromptBaseChanged) {
		t.Fatalf("old base revision published=%v", err)
	}
	state, err = db.PublishPrompt(ctx, p.ID, "", state.Version, 2, newBase, "reviewed-publish")
	if err != nil {
		t.Fatal(err)
	}
	state, err = db.RevertPrompt(ctx, p.ID, "", state.Version, newBase, "revert-current-yaml")
	if err != nil || state.Override || state.PublishedRevision != nil || state.CurrentRevision != 3 {
		t.Fatalf("YAML revert=%+v %v", state, err)
	}
}

func TestPromptCapacityAndRevisionLimitsPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	if err := db.EnsureDeclaredTeams(ctx, []config.Key{{Team: "platform"}}); err != nil {
		t.Fatal(err)
	}
	p := managedPrompt()
	declared := make([]store.PromptRef, 1000)
	for i := range declared {
		declared[i] = store.PromptRef{Team: p.Team, ID: fmt.Sprintf("declared-%04d", i)}
	}
	if _, err := db.SavePrompt(ctx, p, 0, store.PromptBase{Declared: declared}, "over-capacity"); !errors.Is(err, store.ErrPromptCapacity) {
		t.Fatalf("inventory cap=%v", err)
	}
	state := store.PromptState{}
	for range 100 {
		var err error
		state, err = db.SavePrompt(ctx, p, state.Version, store.PromptBase{}, "bounded-revision")
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SavePrompt(ctx, p, state.Version, store.PromptBase{}, "revision-overflow"); !errors.Is(err, store.ErrPromptCapacity) {
		t.Fatalf("revision cap=%v", err)
	}
	if _, err := db.PublishPrompt(ctx, p.ID, "", state.Version, 1, store.PromptBase{}, "publish-history-at-cap"); err != nil {
		t.Fatalf("existing revision cannot publish at cap: %v", err)
	}
}
