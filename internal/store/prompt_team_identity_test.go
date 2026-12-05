package store

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Migration 421 moves a database from the gateway-wide prompt ID to the
// team and ID: the keys and constraints it leaves are the ones a fresh
// database has, every prompt, revision and label stored before survives
// with its team, a second run changes nothing, and a second team can then
// use an ID another team holds.
func TestPromptTeamIdentityMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	admin := WithAuditActor(ctx, "bootstrap_admin")
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('pti-a','A','console'),('pti-b','B','console')`); err != nil {
		t.Fatal(err)
	}
	shape := func() string {
		t.Helper()
		var out string
		if err := s.pool.QueryRow(ctx, `SELECT concat_ws(E'\n',
 (SELECT string_agg(conrelid::regclass||' '||conname||' '||pg_get_constraintdef(oid),E'\n' ORDER BY conrelid::regclass::text,conname) FROM pg_constraint WHERE conrelid IN ('gateway_prompt_states'::regclass,'gateway_prompt_revisions'::regclass,'gateway_prompt_labels'::regclass)),
 (SELECT string_agg(indexname||' '||indexdef,E'\n' ORDER BY indexname) FROM pg_indexes WHERE tablename IN ('gateway_prompt_states','gateway_prompt_revisions','gateway_prompt_labels')),
 (SELECT string_agg(table_name||'.'||column_name||' '||is_nullable,E'\n' ORDER BY table_name,column_name) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name IN ('gateway_prompt_states','gateway_prompt_revisions','gateway_prompt_labels')))`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	fresh := shape()

	// Stored on the current schema, then the schema put back in its shape
	// before 421: the revisions lose their team.
	stored := delegatedDefinition("legacy-api", "pti-a")
	state, err := s.SavePrompt(admin, stored, 0, PromptBase{}, "legacy-save")
	if err != nil {
		t.Fatal(err)
	}
	if state, err = s.PublishPrompt(admin, stored.ID, "pti-a", state.Version, 1, PromptBase{}, "legacy-publish"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.DeployPromptLabel(admin, PromptLabelDeploy{ID: stored.ID, Team: "pti-a", Label: "production", Revision: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.pool.Exec(ctx, `ALTER TABLE gateway_prompt_states DROP CONSTRAINT gateway_prompt_current_revision_fk, DROP CONSTRAINT gateway_prompt_published_revision_fk;
ALTER TABLE gateway_prompt_revisions DROP CONSTRAINT gateway_prompt_revisions_prompt_fk, DROP CONSTRAINT gateway_prompt_revisions_pkey;
ALTER TABLE gateway_prompt_states DROP CONSTRAINT gateway_prompt_states_pkey;
ALTER TABLE gateway_prompt_revisions DROP COLUMN team;
ALTER TABLE gateway_prompt_states ADD CONSTRAINT gateway_prompt_states_pkey PRIMARY KEY(id);
ALTER TABLE gateway_prompt_revisions ADD CONSTRAINT gateway_prompt_revisions_pkey PRIMARY KEY(prompt_id,revision), ADD CONSTRAINT gateway_prompt_revisions_prompt_id_fkey FOREIGN KEY(prompt_id) REFERENCES gateway_prompt_states(id);
ALTER TABLE gateway_prompt_states ADD CONSTRAINT gateway_prompt_current_revision_fk FOREIGN KEY(id,current_revision) REFERENCES gateway_prompt_revisions(prompt_id,revision) DEFERRABLE INITIALLY DEFERRED,
 ADD CONSTRAINT gateway_prompt_published_revision_fk FOREIGN KEY(id,published_revision) REFERENCES gateway_prompt_revisions(prompt_id,revision) DEFERRABLE INITIALLY DEFERRED;
CREATE INDEX gateway_prompt_team_idx ON gateway_prompt_states(team,id);
ALTER TABLE gateway_prompt_labels DROP CONSTRAINT gateway_prompt_labels_pkey, ADD CONSTRAINT gateway_prompt_labels_pkey PRIMARY KEY(prompt_id,label);
DELETE FROM gateway_schema_migrations WHERE version=421`); err != nil {
		t.Fatal(err)
	}
	if shape() == fresh {
		t.Fatal("the schema was not put back in its old shape")
	}
	// A prompt with two revisions, the second published, and a label,
	// written in the old shape.
	old := delegatedDefinition("legacy-sql", "pti-b")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_prompt_states(id,team,name,description,version,current_revision,published_revision,revision_count,is_override,disabled,base_fingerprint) VALUES($1,$2,$3,'',3,2,2,2,true,false,'')`, old.ID, old.Team, old.Name); err != nil {
		t.Fatal(err)
	}
	for revision, text := range map[int]string{1: "old first", 2: "old second"} {
		p := old
		p.Messages = []config.PromptMessage{{Role: "system", Content: text}}
		body, _ := json.Marshal(p)
		hash, e := config.PromptFingerprint(p)
		if e != nil {
			t.Fatal(e)
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_prompt_revisions(prompt_id,revision,content_hash,base_fingerprint,source,body,actor,request_id) VALUES($1,$2,$3,'','console',$4,'bootstrap_admin','legacy')`, old.ID, revision, hash, string(body)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_prompt_labels(prompt_id,label,team_id,revision) VALUES($1,'staging',$2,1)`, old.ID, old.Team); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if run == 2 {
			if _, err = tx.Exec(ctx, `DELETE FROM gateway_schema_migrations WHERE version=421`); err != nil {
				t.Fatal(err)
			}
		}
		if err = migratePromptTeamIdentity(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal("run", run, err)
		}
		if got := shape(); got != fresh {
			t.Fatalf("run %d leaves\n%s\nwhere a fresh database has\n%s", run, got, fresh)
		}
	}

	// Every row survived with its team.
	var revisions, labels int
	if err = s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_prompt_revisions WHERE (team='pti-a' AND prompt_id='legacy-api') OR (team='pti-b' AND prompt_id='legacy-sql')),
 (SELECT count(*) FROM gateway_prompt_labels WHERE (team_id='pti-a' AND prompt_id='legacy-api') OR (team_id='pti-b' AND prompt_id='legacy-sql'))`).Scan(&revisions, &labels); err != nil || revisions != 3 || labels != 2 {
		t.Fatal("rows after the migration", revisions, labels, err)
	}
	st, v, err := s.PromptDetail(admin, old.ID, "", 0, PromptProfileAccess{Published: true})
	if err != nil || st.Team != "pti-b" || st.Version != 3 || v.Revision != 2 || v.Prompt.Messages[0].Content != "old second" {
		t.Fatalf("the old-shape prompt reads %+v %+v %v", st, v, err)
	}
	if l, err := s.PromptLabels(ctx, old.ID, "pti-b"); err != nil || len(l) != 1 || l[0].Label != "staging" || l[0].Revision != 1 {
		t.Fatal("the old-shape label", l, err)
	}
	if v, _, err := s.LabeledPromptJSONForTeam(ctx, stored.ID, "pti-a", "production", 0, PromptBase{}, nil, nil, nil, false); err != nil || v.Revision != 1 {
		t.Fatal("the stored label", v.Revision, err)
	}

	// A second team now uses the same IDs, each its own prompt.
	for _, id := range []string{stored.ID, old.ID} {
		other := "pti-b"
		if id == old.ID {
			other = "pti-a"
		}
		p := delegatedDefinition(id, other)
		if _, err = s.SavePrompt(admin, p, 0, PromptBase{}, "second-team-"+id); err != nil {
			t.Fatal("a second team's prompt of", id, err)
		}
		if _, _, err = s.PromptDetail(admin, id, "", 0); !errors.Is(err, ErrPromptAmbiguous) {
			t.Fatal("an ID two teams hold, without a team", id, err)
		}
		if st, _, err := s.PromptDetail(admin, id, other, 0); err != nil || st.Team != other || st.CurrentRevision != 1 {
			t.Fatal("the second team's prompt of", id, st, err)
		}
	}
}
