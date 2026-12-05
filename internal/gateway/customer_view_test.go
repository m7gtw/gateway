package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// A trusted key's batch charges every line to its customer and
// records it; an evaluation run charges its model calls to a customer of
// its team; a view token reads only its own scope, never another member's,
// and stops at revocation or expiry.
func TestCustomerBatchesEvalsAndSelfServiceViewPostgres(t *testing.T) {
	f := newCustomerFixture(t, "batches", "evals", "customer_self_service")
	editLiveConfig(f.s, func(cfg *config.Config) {
		cfg.Keys[0].Scopes = append(f.s.config.Load().Keys[0].Scopes, "batches:write")
	})
	if w := f.admin("PUT", "/trusted-keys/"+f.s.base.Keys[0].ID, `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, path := range []string{"/organizations/" + f.team + "/acme", "/organizations/" + f.team + "/acme/members/alice", "/organizations/" + f.team + "/acme/members/bob"} {
		if w := f.admin("PUT", path, `{}`); w.Code != 200 {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	do := func(method, path string, body []byte, contentType string, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(w, r)
		return w
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("purpose", "batch")
	fw, _ := mw.CreateFormFile("file", "in.jsonl")
	for _, id := range []string{"one", "two"} {
		_, _ = fw.Write([]byte(`{"custom_id":"` + id + `","method":"POST","url":"/v1/chat/completions","body":{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}}` + "\n"))
	}
	_ = mw.Close()
	up := do("POST", "/v1/files", buf.Bytes(), mw.FormDataContentType(), nil)
	var file struct{ ID string }
	if json.Unmarshal(up.Body.Bytes(), &file) != nil || up.Code != 200 {
		t.Fatal("upload", up.Code, up.Body.String())
	}
	batchBody := []byte(`{"input_file_id":"` + file.ID + `","endpoint":"/v1/chat/completions","completion_window":"24h"}`)
	if w := do("POST", "/v1/batches", batchBody, "application/json", map[string]string{config.CustomerOrgHeader: "ghost"}); w.Code != 422 || !strings.Contains(w.Body.String(), "customer_unknown") {
		t.Fatal("unknown batch customer", w.Code, w.Body.String())
	}
	created := do("POST", "/v1/batches", batchBody, "application/json", map[string]string{config.CustomerOrgHeader: "acme", config.CustomerMemberHeader: "alice"})
	var batch struct{ ID string }
	if json.Unmarshal(created.Body.Bytes(), &batch) != nil || created.Code != 200 {
		t.Fatal("batch", created.Code, created.Body.String())
	}
	deadline := time.Now().Add(15 * time.Second)
	var state map[string]any
	for time.Now().Before(deadline) {
		_ = json.Unmarshal(do("GET", "/v1/batches/"+batch.ID, nil, "", nil).Body.Bytes(), &state)
		if state["status"] == "completed" || state["status"] == "failed" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	var lines int
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_usage_events WHERE request_id LIKE 'batch.'||$1||'.%' AND customer_org='acme' AND customer_member='alice' AND status=200`, batch.ID).Scan(&lines); err != nil || lines != 2 || state["status"] != "completed" {
		t.Fatal("batch lines must be charged to the customer", lines, state, err)
	}
	var stored string
	if err := f.conn.QueryRow(context.Background(), `SELECT customer_member FROM gateway_batches WHERE id=$1`, batch.ID).Scan(&stored); err != nil || stored != "alice" {
		t.Fatal("batch customer", stored, err)
	}

	// Evaluation run charged to bob.
	ds := f.adminRaw("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+f.team+`","name":"customer-eval"}`)
	var dataset struct{ ID string }
	if json.Unmarshal(ds.Body.Bytes(), &dataset) != nil || dataset.ID == "" {
		t.Fatal("dataset", ds.Code, ds.Body.String())
	}
	if w := f.adminRaw("PUT", "/api/v1/admin/evals/datasets/"+dataset.ID+"/items/q1", `{"input":"hello"}`); w.Code != 200 {
		t.Fatal("item", w.Code, w.Body.String())
	}
	if w := f.adminRaw("POST", "/api/v1/admin/evals/runs", `{"name":"ghost","dataset_id":"`+dataset.ID+`","model":"public","customer":{"org":"acme","member":"ghost"}}`); w.Code != 422 {
		t.Fatal("unknown run customer", w.Code, w.Body.String())
	}
	run := f.adminRaw("POST", "/api/v1/admin/evals/runs", `{"name":"bob","dataset_id":"`+dataset.ID+`","model":"public","customer":{"org":"acme","member":"bob"}}`)
	var runOut struct {
		ID          string `json:"id"`
		CustomerOrg string `json:"customer_org"`
	}
	if json.Unmarshal(run.Body.Bytes(), &runOut) != nil || run.Code != 201 || runOut.CustomerOrg != "acme" {
		t.Fatal("run", run.Code, run.Body.String())
	}
	var evalRows int
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_ = f.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_usage_events WHERE request_id='eval.'||$1||'.q1' AND customer_member='bob' AND status=200`, runOut.ID).Scan(&evalRows)
		if evalRows == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if evalRows != 1 {
		t.Fatal("run model call not charged to the customer")
	}
	// Judge calls are charged to the run's customer too, and refused, not
	// retried, when its ceiling is exhausted.
	evW := f.adminRaw("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+f.team+`","name":"judge","judge_model":"cheap","prompt":"Answer: {{output}}\nIs it fine?","output":{"data_type":"boolean"}}`)
	var evaluator struct{ ID string }
	if json.Unmarshal(evW.Body.Bytes(), &evaluator) != nil || evaluator.ID == "" {
		t.Fatal("evaluator", evW.Code, evW.Body.String())
	}
	runJudged := func(name string) string {
		w := f.adminRaw("POST", "/api/v1/admin/evals/runs", `{"name":"`+name+`","dataset_id":"`+dataset.ID+`","model":"public","evaluator_ids":["`+evaluator.ID+`"],"customer":{"org":"acme","member":"bob"}}`)
		var out struct{ ID string }
		if json.Unmarshal(w.Body.Bytes(), &out) != nil || w.Code != 201 {
			t.Fatal("judged run", w.Code, w.Body.String())
		}
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			var status string
			_ = f.conn.QueryRow(context.Background(), `SELECT status FROM gateway_eval_runs WHERE id=$1`, out.ID).Scan(&status)
			if status == "completed" || status == "failed" {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		return out.ID
	}
	judged := runJudged("judged")
	var judgeRows, judgeOthers int
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE customer_member='bob'),count(*) FILTER (WHERE customer_member IS NULL) FROM gateway_usage_events WHERE request_id LIKE 'eval.'||$1||'.q1.judge.%'`, judged).Scan(&judgeRows, &judgeOthers); err != nil || judgeRows == 0 || judgeOthers != 0 {
		rows, _ := f.conn.Query(context.Background(), `SELECT request_id,status,coalesce(customer_member,'') FROM gateway_usage_events WHERE request_id LIKE 'eval.%' ORDER BY id`)
		var seen []string
		for rows.Next() {
			var id, m string
			var st int
			_ = rows.Scan(&id, &st, &m)
			seen = append(seen, id+"/"+strconv.Itoa(st)+"/"+m)
		}
		rows.Close()
		var runErr, items string
		_ = f.conn.QueryRow(context.Background(), `SELECT coalesce(r.error,'')||' '||r.status,(SELECT string_agg(coalesce(i.error,'')||':'||i.status,',') FROM gateway_eval_run_items i WHERE i.run_id=r.id) FROM gateway_eval_runs r WHERE r.id=$1`, judged).Scan(&runErr, &items)
		t.Fatal("judge calls must be charged to the run's customer", judgeRows, judgeOthers, err, seen, runErr, items)
	}
	bobRecord := f.admin("GET", "/organizations/"+f.team+"/acme", ``)
	var acme struct {
		Members []struct {
			ID      string `json:"id"`
			Version int64  `json:"version"`
		} `json:"members"`
	}
	_ = json.Unmarshal(bobRecord.Body.Bytes(), &acme)
	bobVersion := int64(0)
	for _, m := range acme.Members {
		if m.ID == "bob" {
			bobVersion = m.Version
		}
	}
	if w := f.admin("PUT", "/organizations/"+f.team+"/acme/members/bob", `{"version":`+strconv.FormatInt(bobVersion, 10)+`,"model_allowances":[{"model":"cheap","budget_usd":"0.000001","budget_period":"day"}]}`); w.Code != 200 {
		t.Fatal("bob allowance", w.Code, w.Body.String())
	}
	refused := runJudged("refused")
	var refusedRows int
	var refusedStatus int
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*),coalesce(max(status),0) FROM gateway_usage_events WHERE request_id LIKE 'eval.'||$1||'.q1.judge.%' AND customer_member='bob'`, refused).Scan(&refusedRows, &refusedStatus); err != nil || refusedRows != 1 || refusedStatus != 429 {
		t.Fatal("an exhausted customer must refuse the judge once, without retries", refusedRows, refusedStatus, err)
	}

	// View tokens: alice reads only alice.
	mint := func(body string) (int, string, string) {
		w := f.admin("POST", "/organizations/"+f.team+"/acme/view-tokens", body)
		var out struct {
			Token     string `json:"token"`
			ViewToken struct {
				ID string `json:"id"`
			} `json:"view_token"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out.Token, out.ViewToken.ID
	}
	code, alice, aliceID := mint(`{"member":"alice","ttl_minutes":30}`)
	if code != 201 || !strings.HasPrefix(alice, "gwcv_") {
		t.Fatal("mint", code)
	}
	if code, _, _ := mint(`{"member":"ghost"}`); code != 404 {
		t.Fatal("token for an unknown member", code)
	}
	if code, _, _ := mint(`{"ttl_minutes":999999}`); code != 422 {
		t.Fatal("ttl above the ceiling", code)
	}
	view := func(token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/v1/customer-view", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(w, r)
		return w
	}
	w := view(alice)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"member":"alice"`) || !strings.Contains(w.Body.String(), `"requests":2`) || strings.Contains(w.Body.String(), "bob") || strings.Contains(w.Body.String(), f.team) {
		t.Fatal("alice's view", w.Code, w.Body.String())
	}
	_, org, _ := mint(`{}`)
	if w := view(org); w.Code != 200 || !strings.Contains(w.Body.String(), `"scope":"organization"`) || strings.Contains(w.Body.String(), `"requests":2,`) {
		t.Fatal("organization view", w.Code, w.Body.String())
	}
	if w := view(testToken); w.Code != 401 {
		t.Fatal("a gateway key opened the view", w.Code)
	}
	// A credential of another team cannot revoke; the owner can.
	if w := f.admin("POST", "/view-tokens/"+f.team+"/"+aliceID+"/revoke", ``); w.Code != 204 {
		t.Fatal("revoke", w.Code, w.Body.String())
	}
	if w := view(alice); w.Code != 401 {
		t.Fatal("revoked token still reads", w.Code)
	}
	if _, err := f.conn.Exec(context.Background(), `UPDATE gateway_customer_view_tokens SET created_at=now()-interval '2 hours',expires_at=now()-interval '1 hour' WHERE member IS NULL`); err != nil {
		t.Fatal(err)
	}
	if w := view(org); w.Code != 401 {
		t.Fatal("expired token still reads", w.Code)
	}
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["customer_self_service"] = false })
	if w := view(org); w.Code != 404 {
		t.Fatal("flag off", w.Code)
	}
}

func (f customerFixture) adminRaw(method, path, body string) *httptest.ResponseRecorder {
	return adminProviderRequest(f.s, method, path, f.cookie, f.csrf, body)
}
