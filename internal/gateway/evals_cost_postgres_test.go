package gateway

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// Experiments show the cost of each run and item, computed from
// the ledger the gateway already writes (usage events, valuations and
// charge lines of the item's call and of its judge calls). A fallback item
// whose first send has no price is partial with the known amount; an item
// with no known amount is unknown, never zero; usage of another team or a
// look-alike request ID does not count; readers without valuation rights
// see no cost.
func TestEvalRunLedgerCostPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Features["evals"], c.Features["usage_valuation"] = true, true
	write := func(method, path, body string) string {
		got := adminProviderRequest(s, method, path, admin, csrf, body)
		if got.Code >= 300 {
			t.Fatal(method, path, got.Code, got.Body.String())
		}
		return got.Body.String()
	}
	var team, other store.Team
	json.Unmarshal([]byte(write("POST", "/api/admin/teams", `{"name":"Costs"}`)), &team)
	json.Unmarshal([]byte(write("POST", "/api/admin/teams", `{"name":"Elsewhere"}`)), &other)
	var ds store.EvalDataset
	json.Unmarshal([]byte(write("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+team.ID+`","name":"capitals"}`)), &ds)

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err, sql)
		}
	}
	exec(`INSERT INTO gateway_eval_runs(id,team_id,name,dataset_id,dataset_as_of,model,evaluators,status,total,done,created_by) VALUES('run_cost',$1,'cost',$2,now(),'chat-default','[]','completed',4,4,'test'),('run_empty',$1,'empty',$2,now(),'chat-default','[]','completed',1,1,'test')`, team.ID, ds.ID)
	exec(`INSERT INTO gateway_eval_run_items(run_id,item_id,status,input,request_id) VALUES
 ('run_cost','fr','completed','"France"','eval.run_cost.fr'),
 ('run_cost','de','completed','"Germany"','eval.run_cost.de'),
 ('run_cost','it','completed','"Italy"','eval.run_cost.it'),
 ('run_cost','es','failed','"Spain"',NULL),
 ('run_empty','x','completed','"X"','eval.run_empty.x')`)
	// usage inserts one event and returns its id.
	usage := func(requestID, principal, team string) int64 {
		t.Helper()
		var id int64
		if err := conn.QueryRow(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms) VALUES(now(),$1,'',$2,$2,$3,'chat','m','a',200,1) RETURNING id`, requestID, principal, team).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	valued := func(id int64, state string, amount any) {
		t.Helper()
		exec(`INSERT INTO gateway_usage_valuations(usage_id,state,reason,amount_usd) VALUES($1,$2,'test',$3::numeric)`, id, state, amount)
	}
	line := func(id int64, attempt int, state string, amount any, final bool) {
		t.Helper()
		exec(`INSERT INTO gateway_usage_charge_lines(usage_id,attempt,provider,model,outcome,status,final,state,reason,amount_usd) VALUES($1,$2,'a','m',$3,200,$4,$5,'test',$6::numeric)`, id, attempt, map[bool]string{true: "answered", false: "provider_error"}[final], final, state, amount)
	}
	// fr: a known item call and a known judge call.
	valued(usage("eval.run_cost.fr", "eval:run_cost", team.ID), "known", "0.000001860000000000000000")
	valued(usage("eval.run_cost.fr.judge.ev_1.0", "eval:run_cost", team.ID), "known", "0.0000025")
	// de: a fallback whose first send has no price (partial: the known
	// line counts) and a judge call with no valuation at all.
	fallback := usage("eval.run_cost.de", "eval:run_cost", team.ID)
	valued(fallback, "partial", nil)
	line(fallback, 1, "unknown", nil, false)
	line(fallback, 2, "known", "0.00000186", true)
	usage("eval.run_cost.de.judge.ev_1.0", "eval:run_cost", team.ID)
	// it: nothing known.
	valued(usage("eval.run_cost.it", "eval:run_cost", team.ID), "unknown", nil)
	// Neither counts: the same request ID in another team, and a request
	// that only looks like a judge call of fr (no ".judge." prefix match).
	valued(usage("eval.run_cost.fr", "eval:run_cost", other.ID), "known", "5")
	valued(usage("eval.run_cost.frx.judge.ev_1.0", "eval:run_cost", team.ID), "known", "7")
	valued(usage("eval.run_cost.fr_judge", "eval:run_cost", team.ID), "known", "11")

	var detail struct {
		Run   store.EvalRun       `json:"run"`
		Items []store.EvalRunItem `json:"items"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/runs/run_cost", admin).Body.Bytes(), &detail)
	costOf := map[string]*store.LedgerCost{}
	for _, it := range detail.Items {
		costOf[it.ItemID] = it.Cost
	}
	check := func(name string, got *store.LedgerCost, state, amount string, requests, unvalued int) {
		t.Helper()
		if got == nil {
			t.Fatalf("%s: no cost", name)
		}
		if got.State != state || !sameDecimal(got.KnownUSD, amount) || got.Requests != requests || got.UnvaluedRequests != unvalued {
			t.Fatalf("%s: %+v, want %s %s %d/%d", name, *got, state, amount, requests, unvalued)
		}
	}
	check("fr", costOf["fr"], "known", "0.00000436", 2, 0)
	check("de", costOf["de"], "partial", "0.00000186", 2, 2)
	check("it", costOf["it"], "unknown", "0", 1, 1)
	if costOf["es"] != nil {
		t.Fatalf("an item that made no call has no cost: %+v", *costOf["es"])
	}
	check("run", detail.Run.Cost, "partial", "0.00000622", 5, 3)
	if detail.Items[0].RequestID == "" {
		t.Fatal("run items carry their request id")
	}

	var list struct {
		Data []store.EvalRun `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/runs", admin).Body.Bytes(), &list)
	for _, r := range list.Data {
		switch r.ID {
		case "run_cost":
			check("listed run", r.Cost, "partial", "0.00000622", 5, 3)
		case "run_empty":
			if r.Cost != nil {
				t.Fatalf("a run with no request in the ledger has no cost: %+v", *r.Cost)
			}
		}
	}

	// Without usage_valuation no reader sees a cost (the request journey's
	// rule).
	c.Features["usage_valuation"] = false
	detail.Run.Cost, detail.Items = nil, nil
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/runs/run_cost", admin).Body.Bytes(), &detail)
	if detail.Run.Cost != nil || detail.Items[0].Cost != nil {
		t.Fatal("cost shown with usage_valuation off")
	}
	list.Data = nil
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/runs", admin).Body.Bytes(), &list)
	for _, r := range list.Data {
		if r.Cost != nil {
			t.Fatal("listed cost with usage_valuation off", r.ID)
		}
	}
}

// sameDecimal compares two non-negative decimal strings exactly, ignoring
// trailing zeros of the fraction.
func sameDecimal(a, b string) bool {
	norm := func(v string) string {
		if strings.Contains(v, ".") {
			v = strings.TrimRight(strings.TrimRight(v, "0"), ".")
		}
		return v
	}
	return norm(a) == norm(b)
}
