package store

import (
	"encoding/json"
	"testing"
	"time"
)

// Migration 240's backfill: the current definition of every evaluator is
// a version, an earlier definition an experiment run snapshotted is
// recovered as an older one, a snapshot of another team's evaluator is
// not, and running it again changes nothing.
func TestEvaluatorVersionBackfillPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	id := "ev_backfill_" + time.Now().Format("150405.000000")
	exec(`INSERT INTO gateway_eval_evaluators(id,team_id,name,judge_model,prompt,output,version) VALUES($1,'team-a',$1,'judge','Judge {{input}} and {{output}} now','{"data_type":"boolean"}',3)`, id)
	exec(`INSERT INTO gateway_eval_datasets(id,team_id,name) VALUES($1,'team-a',$1) ON CONFLICT DO NOTHING`, "ds_"+id)
	snapshot := func(version int, prompt string) string {
		raw, _ := json.Marshal([]map[string]any{{"id": id, "team_id": "team-a", "name": id, "judge_model": "judge", "prompt": prompt, "output": map[string]any{"data_type": "boolean"}, "version": version, "created_at": "2026-01-01T00:00:00Z", "output_definition": map[string]any{"data_type": "boolean"}}})
		return string(raw)
	}
	run := func(suffix, team, evaluators string) {
		exec(`INSERT INTO gateway_eval_runs(id,team_id,name,dataset_id,dataset_as_of,model,evaluators,status,created_by) VALUES($1,$2,$1,$3,now(),'m',$4::jsonb,'completed','t')`, "run_"+id+suffix, team, "ds_"+id, evaluators)
	}
	run("a", "team-a", snapshot(1, "Judge {{input}} and {{output}} first"))
	run("b", "team-a", snapshot(3, "a snapshot of the current version never replaces it"))
	run("c", "team-b", snapshot(2, "another team's snapshot of this ID"))
	run("d", "team-a", `{"not":"a list"}`)
	exec(`DELETE FROM gateway_eval_evaluator_versions WHERE evaluator_id=$1`, id)
	for i := 0; i < 2; i++ {
		exec(evaluatorVersionBackfill)
	}
	versions, err := s.EvaluatorVersions(ctx, id, 10)
	if err != nil || len(versions) != 2 {
		t.Fatalf("versions: %v %v", versions, err)
	}
	current, recovered := versions[0], versions[1]
	if current.Version != 3 || current.Source != "migration" || recovered.Version != 1 || recovered.Source != "recovered_from_run" {
		t.Fatalf("versions: %+v / %+v", current, recovered)
	}
	now, err := current.Evaluator()
	if err != nil || now.Prompt != "Judge {{input}} and {{output}} now" || now.Scope != "span" || now.SampleRate != 1 || now.Type != EvaluatorTypeLLM || now.ID != id || now.Version != 3 {
		t.Fatalf("current spec: %+v %v", now, err)
	}
	old, err := recovered.Evaluator()
	if err != nil || old.Prompt != "Judge {{input}} and {{output}} first" || old.Version != 1 || old.TeamID != "team-a" {
		t.Fatalf("recovered spec: %+v %v", old, err)
	}
	var spec map[string]any
	if json.Unmarshal(recovered.Spec, &spec) != nil || spec["output_definition"] != nil || spec["id"] != nil || spec["version"] != nil {
		t.Fatalf("recovered spec keeps run fields: %s", recovered.Spec)
	}
}
