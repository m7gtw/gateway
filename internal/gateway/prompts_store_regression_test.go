package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestPromptReviewRenderSerializesWithCommittedDisableWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	p := reviewPrompt()
	p.Team = "platform"
	state, err := f.db.SavePrompt(ctx, p, 0, store.PromptBase{}, "review-save")
	if err != nil {
		t.Fatal(err)
	}
	state, err = f.db.PublishPrompt(ctx, p.ID, "", state.Version, state.CurrentRevision, store.PromptBase{}, "review-publish")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(f.url)
	if err != nil {
		t.Fatal(err)
	}
	application := "prompt-review-" + corekit.RandomHex(6)
	query := u.Query()
	query.Set("application_name", application)
	u.RawQuery = query.Encode()
	renderDB, err := openTestStore(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer renderDB.Close()
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `SELECT id FROM gateway_prompt_states WHERE id=$1 FOR UPDATE`, p.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, messages, err := renderDB.RenderPublishedPrompt(ctx, p.ID, "", state.Version, store.PromptBase{}, map[string]string{"name": "synthetic"})
		if err == nil && len(messages) > 0 {
			done <- errors.New("render published content without waiting for concurrent state change")
			return
		}
		done <- err
	}()
	// Observe the blocked SQL operation rather than relying on scheduler timing.
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
waitForLock:
	for {
		var waiting bool
		if _, err = tx.Exec(ctx, `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatal(err)
		}
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND application_name=$1 AND wait_event_type='Lock' AND query LIKE '%gateway_prompt_states WHERE team=$1 AND id=$2 FOR SHARE%')`, application).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break waitForLock
		}
		select {
		case err = <-done:
			t.Fatalf("render failed to serialize behind state lock: %v", err)
		case <-deadline.C:
			t.Fatal("render did not enter bounded state lock")
		case <-tick.C:
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_prompt_states SET disabled=true,version=version+1 WHERE id=$1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if !errors.Is(err, store.ErrConflict) && !errors.Is(err, store.ErrPromptDisabled) {
			t.Fatalf("disabled version rendered: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("render remained blocked after state lock release")
	}
}

func TestPromptReviewDraftMetadataAndOwnershipSurviveTombstoneWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	ctx := context.Background()
	p := reviewPrompt()
	p.Team = "platform"
	p.Messages[0].Content = "private-synthetic-template {{name}}"
	state, err := f.db.SavePrompt(ctx, p, 0, store.PromptBase{}, "review-save-private")
	if err != nil {
		t.Fatal(err)
	}
	state, err = f.db.PublishPrompt(ctx, p.ID, "", state.Version, state.CurrentRevision, store.PromptBase{}, "review-publish-private")
	if err != nil {
		t.Fatal(err)
	}
	p.Messages[0].Content = "unpublished-synthetic-template {{name}}"
	state, err = f.db.SavePrompt(ctx, p, state.Version, store.PromptBase{}, "review-save-draft")
	if err != nil {
		t.Fatal(err)
	}
	_, messages, err := f.db.RenderPublishedPrompt(ctx, p.ID, "", state.Version, store.PromptBase{}, map[string]string{"name": "original-value"})
	if err != nil || len(messages) != 1 || messages[0].Content != "private-synthetic-template original-value" {
		t.Fatalf("draft implicitly replaced published revision: %v %v", messages, err)
	}
	inventory, err := f.db.PromptInventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	revisions, err := f.db.PromptVersions(ctx, p.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal([]any{inventory, revisions})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "synthetic-template") || strings.Contains(string(raw), "original-value") || strings.Contains(string(raw), "{{name}}") {
		t.Fatal("metadata inventory exposed prompt or rendered variables")
	}
	state, err = f.db.RevertPrompt(ctx, p.ID, "", state.Version, store.PromptBase{}, "review-delete")
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.db.CreateTeam(ctx, "Another synthetic owner", "review-team")
	if err != nil {
		t.Fatal(err)
	}
	p.Team = other.ID
	if _, err = f.db.SavePrompt(ctx, p, state.Version, store.PromptBase{}, "review-owner-aba"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("tombstone allowed owner replacement: %v", err)
	}
	_, messages, err = f.db.RenderPublishedPrompt(ctx, p.ID, "", state.Version, store.PromptBase{}, map[string]string{"name": "must-not-return"})
	if !errors.Is(err, store.ErrPromptDisabled) || messages != nil {
		t.Fatalf("deleted publication rendered: %v %v", messages, err)
	}
}

func TestPromptReviewHTTPVariableErrorsArePrivateAndDoNotLeakWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	for _, flag := range []string{"prompt_registry", "prompt_management", "prompt_render"} {
		f.server.base.Features[flag] = true
	}
	f.server.config.Store(f.server.base)
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	p := reviewPrompt()
	p.Team = "platform"
	p.Variables["name"] = config.PromptVariable{Required: true, MaxLength: 8}
	state, err := f.db.SavePrompt(context.Background(), p, 0, store.PromptBase{}, "review-http-save")
	if err != nil {
		t.Fatal(err)
	}
	state, err = f.db.PublishPrompt(context.Background(), p.ID, "", state.Version, state.CurrentRevision, store.PromptBase{}, "review-http-publish")
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"version":%d,"expected_base_fingerprint":"","variables":{"name":"private-synthetic-input"}}`, state.Version)
	got := adminProviderRequest(f.server, "POST", "/api/v1/admin/prompts/"+p.ID+"/render", f.cookie, f.csrf, body)
	if got.Code != 422 {
		t.Fatalf("invalid variable was treated as storage failure: %d", got.Code)
	}
	if !strings.Contains(got.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("render validation error is cacheable")
	}
	if strings.Contains(got.Body.String(), "private-synthetic-input") || strings.Contains(got.Body.String(), "Hello") {
		t.Fatal("render error exposed current variable or template")
	}
}
