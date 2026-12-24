package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// A record fetched by its ID is as isolated as the lists that show
// it. Globex's team records a request (with its capture, trace, span,
// session, results, alert, comment, review item and experiment run) and
// owns a dataset, a review queue and an evaluator. Every route that reads
// one of them by ID answers Globex's own team administrator, and never
// Acme's team administrator, Acme's organization administrator or Acme's
// key. The moved-team tests hold the other half of the rule (a team that
// changed organization).
func TestOrganizationIsolationReadsByIDPostgres(t *testing.T) {
	l := newLadderLab(t, false)
	team := l.globTeam
	token := "gw_globex_reads_token_with_enough_entropy_" + corekit.RandomHex(8)
	acmeToken := "gw_acme_reads_token_with_enough_entropy_" + corekit.RandomHex(8)
	hash, acmeHash := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(acmeToken))
	scopes := []string{"route:*", "evals:read", "evals:write", "scores:write", "traces:read", "evaluators:read", "reviews:read"}
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"evals_public_api", traceExplorerFlag, corekit.TraceQueryFlag, "alert_rules", "usage_analytics", "usage_query", "request_logs", sessionExplorerFlag, "agent_sessions", publicTraceAPIFlag, "evaluation_tracing", "evaluators", "code_evaluators", evaltypes.AliasEvaluatorUsageFlag, "experiment_traces", "review_multi_annotator"} {
			c.Features[f] = true
		}
		c.Keys = append(c.Keys,
			config.Key{ID: "globex-reads", Principal: "globex-reads", Kind: "service_account", Team: team, SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: scopes},
			config.Key{ID: "acme-reads", Principal: "acme-reads", Kind: "service_account", Team: l.acmeTeam, SHA256: hex.EncodeToString(acmeHash[:]), AllowedModels: []string{"public"}, Scopes: scopes})
	})
	created := func(what, path, body string) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		if got := l.asAdmin("POST", path, body); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &out) != nil || out.ID == "" {
			t.Fatal(what, got.Code, got.Body.String())
		}
		return out.ID
	}
	must := func(what, method, path, body string, want int) {
		t.Helper()
		if got := l.asAdmin(method, path, body); got.Code != want {
			t.Fatal(what, got.Code, got.Body.String())
		}
	}
	keyCall := func(bearer, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+bearer)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		l.s.awaitAfterResponse(context.Background())
		return w
	}

	dataset := created("dataset", "/api/v1/admin/evals/datasets", `{"team_id":"`+team+`","name":"globex-set"}`)
	must("dataset item", "PUT", "/api/v1/admin/evals/datasets/"+dataset+"/items/it1", `{"input":"a globex question"}`, 200)
	must("capture policy", "PUT", "/api/v1/admin/content-capture/policies/"+team, `{"purposes":["audit","evaluation"],"max_bytes":4096}`, 200)
	created("score config", "/api/v1/admin/evals/score-configs", `{"team_id":"`+team+`","name":"tone","data_type":"numeric"}`)
	queue := created("queue", "/api/v1/admin/evals/queues", `{"team_id":"`+team+`","name":"globex-review","score_names":["tone"]}`)
	evaluator := created("evaluator", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team+`","name":"globex-helpful","judge_model":"judge","prompt":"Judge {{input}} and {{output}}","output":{"data_type":"boolean","pass":{"op":"eq","value":1}}}`)

	const request, session, trace = "globex-by-id", "globex-session", "4bf92f3577b34da6a3ce929d0e0e4811"
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(l.chatBody("a globex question", nil, "", false)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", request)
	r.Header.Set(corekit.SessionHeader, session)
	r.Header.Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	l.s.awaitAfterResponse(context.Background())
	if w.Code != 200 {
		t.Fatal("request", w.Code, w.Body.String())
	}
	l.waitFor("the usage event", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND team=$2`, request, team) == 1
	})
	capture := l.captureID(team, request)
	var span string
	l.waitFor("the spans", func() bool {
		var err error
		_, span, _, err = l.s.traceOfRequest(t.Context(), request, nil)
		return err == nil
	})
	var result struct {
		ID string `json:"id"`
	}
	if got := keyCall(token, "POST", "/v1/scores", `{"name":"quality","metric_type":"score","value":0.5,"assessment":"pass","request_id":"`+request+`"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &result) != nil || result.ID == "" {
		t.Fatal("API result", got.Code, got.Body.String())
	}
	must("edit of the result", "PATCH", "/api/v1/admin/evaluations/"+result.ID, `{"value":0.6,"assessment":"pass","reason":"globex-edit","revision":0}`, 200)
	organization, err := l.s.recordedOrganization(t.Context(), team)
	if err != nil {
		t.Fatal(err)
	}
	alert, err := l.db.RaiseAlert(t.Context(), store.AlertRaise{RuleID: "globex-by-id", RuleName: "globex", Scope: config.AlertScopeTeam, Team: team, Group: "by-id", Severity: "info", Title: "alert-of-globex", Detail: map[string]any{"request_id": request}, RecordedOrganization: organization})
	if err != nil {
		t.Fatal(err)
	}
	created("score", "/api/v1/admin/evals/scores", `{"team_id":"`+team+`","name":"tone","data_type":"numeric","value":1,"target":{"type":"request","id":"`+request+`"}}`)
	created("comment", "/api/v1/admin/evals/comments", `{"team_id":"`+team+`","target_type":"request","target_id":"`+request+`","content":"globex-note"}`)
	var linked struct {
		Run struct {
			ID string `json:"id"`
		} `json:"run"`
	}
	if got := keyCall(token, "POST", "/v1/dataset-run-items", `{"dataset_name":"globex-set","run_name":"globex-run","item_id":"it1","output":"a globex answer"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &linked) != nil || linked.Run.ID == "" {
		t.Fatal("run", got.Code, got.Body.String())
	}
	run := linked.Run.ID
	must("queue item", "POST", "/api/v1/admin/evals/queues/"+queue+"/items", `{"targets":[{"type":"request","id":"`+request+`"}]}`, 200)

	// The run as an experiment on the alias "public" (the public API's
	// run names no model), so the alias has one experiment and, through
	// the evaluator's judge, one evaluator: both Globex's.
	l.exec(`UPDATE gateway_eval_runs SET model='public' WHERE id=$1`, run)

	admin, teamQ := "/api/v1/admin", "?team_id="+team
	// Console reads by ID. owner: who must read it (the control that the
	// record exists and the route serves it).
	console := []struct{ name, path string }{
		{"request", admin + "/requests/" + request},
		{"request journey", admin + "/requests/" + request + "/journey"},
		{"request trace", admin + "/requests/" + request + "/trace"},
		{"trace", admin + "/traces/" + trace},
		{"trace records", admin + "/traces/" + trace + "/records"},
		{"trace configuration", admin + "/traces/" + trace + "/configuration?span_id=" + span},
		{"span", admin + "/traces/" + trace + "/spans/" + span},
		{"session", admin + "/sessions/" + session},
		{"session overview", admin + "/sessions/" + session + "/overview"},
		{"session graph", admin + "/sessions/" + session + "/graph"},
		{"session transcript", admin + "/sessions/" + session + "/transcript"},
		{"evaluation capture", admin + "/evals/captures/" + request + "?team=" + team},
		{"evaluation result", admin + "/evaluations/" + result.ID},
		{"evaluation result revisions", admin + "/evaluations/" + result.ID + "/revisions"},
		{"alert", admin + "/alerts/" + alert.Alert.ID},
		{"run", admin + "/evals/runs/" + run},
		{"run evaluations", admin + "/evals/runs/" + run + "/evaluations"},
		{"run traces", admin + "/evals/runs/" + run + "/traces"},
		{"run sessions", admin + "/evals/runs/" + run + "/sessions"},
		{"run trials", admin + "/evals/runs/" + run + "/trials"},
		{"run compared with itself", admin + "/evals/runs/" + run + "/compare/" + run},
		{"dataset", admin + "/evals/datasets/" + dataset},
		{"dataset versions", admin + "/evals/datasets/" + dataset + "/versions"},
		{"dataset item history", admin + "/evals/datasets/" + dataset + "/items/it1/history"},
		{"queue items", admin + "/evals/queues/" + queue + "/items"},
		{"queue export", admin + "/evals/queues/" + queue + "/export"},
		{"evaluator", admin + "/evals/evaluators/" + evaluator},
		{"evaluator versions", admin + "/evals/evaluators/" + evaluator + "/versions"},
		{"evaluator jobs", admin + "/evals/evaluators/" + evaluator + "/jobs"},
		{"evaluator results", admin + "/evals/evaluators/" + evaluator + "/results"},
		{"evaluator runs", admin + "/evals/evaluators/" + evaluator + "/runs"},
		{"evaluator health", admin + "/evals/evaluators/" + evaluator + "/health"},
		{"comment thread", admin + "/evals/comments" + teamQ + "&target_type=request&target_id=" + request},
	}
	// absent turns a path into the same route for IDs nothing has: a
	// stranger must get, for Globex's record, exactly the answer it gets
	// for a record that does not exist (some routes answer an empty page
	// for any ID, and echo the ID asked for).
	other := func(id string) string {
		last := "0"
		if strings.HasSuffix(id, "0") {
			last = "1"
		}
		return id[:len(id)-1] + last
	}
	ids := []string{request, session, trace, span, result.ID, alert.Alert.ID, run, dataset, queue, evaluator, "globex-set", "globex-run", "globex-helpful"}
	absent := func(path string) string {
		for _, id := range ids {
			path = strings.ReplaceAll(path, id, other(id))
		}
		return path
	}
	same := func(found, missing string) bool {
		for _, id := range ids {
			found, missing = strings.ReplaceAll(found, id, "ID"), strings.ReplaceAll(missing, other(id), "ID")
		}
		return found == missing
	}
	strangers := map[string]string{"a team administrator of another organization": l.acmeUser, "the administrator of another organization": l.orgAdmin}
	for _, c := range console {
		own := adminGet(l.s, c.path, l.globexUser)
		if missing := adminGet(l.s, absent(c.path), l.globexUser); own.Code != 200 || same(own.Body.String(), missing.Body.String()) {
			t.Errorf("%s: its own team's administrator does not read it, or reads it like a record that does not exist (the check below would prove nothing): %d %s", c.name, own.Code, own.Body.String())
			continue
		}
		for who, cookie := range strangers {
			got, missing := adminGet(l.s, c.path, cookie), adminGet(l.s, absent(c.path), cookie)
			if got.Code != missing.Code || !same(got.Body.String(), missing.Body.String()) {
				t.Errorf("%s: %s does not read it like a record that does not exist: %d %s (absent: %d %s)", c.name, who, got.Code, got.Body.String(), missing.Code, missing.Body.String())
			}
		}
	}
	// What an alias lists, by its ID: the alias is shared, its experiments
	// and evaluators are each team's. A stranger reads the alias as one
	// nothing of its teams uses.
	for name, c := range map[string][2]string{"experiments of an alias": {admin + "/models/public/experiments", run}, "evaluators of an alias": {admin + "/models/judge/evaluators", evaluator}} {
		if got := adminGet(l.s, c[0], l.globexUser); got.Code != 200 || !strings.Contains(got.Body.String(), c[1]) {
			t.Errorf("%s: its own team's administrator does not read it (the check below would prove nothing): %d %s", name, got.Code, got.Body.String())
			continue
		}
		unused := strings.NewReplacer("/models/public/", "/models/unused-alias/", "/models/judge/", "/models/unused-alias/").Replace(c[0])
		for who, cookie := range strangers {
			got, missing := adminGet(l.s, c[0], cookie), adminGet(l.s, unused, cookie)
			want := strings.NewReplacer(`"unused-alias"`, `"public"`).Replace(missing.Body.String())
			if name == "evaluators of an alias" {
				want = strings.NewReplacer(`"unused-alias"`, `"judge"`).Replace(missing.Body.String())
			}
			if got.Code != 200 || got.Body.String() != want {
				t.Errorf("%s: %s does not read it like an alias nothing of its teams uses: %d %s (unused: %s)", name, who, got.Code, got.Body.String(), missing.Body.String())
			}
		}
	}
	// A reveal reads the content itself.
	if code, _, raw := l.reveal(l.globexUser, capture); code != 200 {
		t.Errorf("reveal by its own team: %d %s", code, raw)
	}
	for who, cookie := range strangers {
		if code, _, raw := l.reveal(cookie, capture); code == 200 || strings.Contains(raw, "a globex question") {
			t.Errorf("reveal: %s opens the capture: %d %s", who, code, raw)
		}
	}
	// The public API, by key.
	public := []struct{ name, path string }{
		{"public trace", "/v1/traces/" + trace},
		{"public dataset", "/v1/datasets/globex-set"},
		{"public dataset items", "/v1/datasets/globex-set/items"},
		{"public dataset runs", "/v1/datasets/globex-set/runs"},
		{"public run", "/v1/datasets/globex-set/runs/globex-run"},
		{"public evaluator", "/v1/evaluators/globex-helpful"},
		{"public review queue", "/v1/review-queues/" + queue},
		{"public review queue items", "/v1/review-queues/" + queue + "/items"},
	}
	for _, c := range public {
		own := keyCall(token, "GET", c.path, "")
		if missing := keyCall(token, "GET", absent(c.path), ""); own.Code != 200 || same(own.Body.String(), missing.Body.String()) {
			t.Errorf("%s: its own team's key does not read it, or reads it like a record that does not exist (the check below would prove nothing): %d %s", c.name, own.Code, own.Body.String())
			continue
		}
		got, missing := keyCall(acmeToken, "GET", c.path, ""), keyCall(acmeToken, "GET", absent(c.path), "")
		if got.Code != missing.Code || !same(got.Body.String(), missing.Body.String()) {
			t.Errorf("%s: a key of another organization does not read it like a record that does not exist: %d %s (absent: %d %s)", c.name, got.Code, got.Body.String(), missing.Code, missing.Body.String())
		}
	}
}

// The same rule for what a key stores and the console then manages:
// files, batches, message batches, containers and their files, vector
// stores with their files, documents and file batches, and a key's
// reports. Globex's key creates each; Acme's key and Acme's team and
// organization administrators get, for each ID, exactly the answer they get
// for an ID that does not exist, on reads and on the calls that would change
// or delete the record. Globex still reads everything afterwards.
func TestOrganizationIsolationResourcesByIDPostgres(t *testing.T) {
	var calls, embedCalls, dims atomic.Int32
	dims.Store(64)
	l := newTenantLab(t, messageBatchUpstream(t, &calls).URL)
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	box, embed := newFakeContainerProvider(t, "box"), fakeEmbeddings(t, &embedCalls, &dims)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		c.Providers = append(c.Providers,
			config.Provider{ID: "box", Protocol: "openai", BaseURL: box.server.URL, APIKeyEnv: "TEST_PROVIDER_KEY"},
			config.Provider{ID: "embed", Protocol: "openai", BaseURL: embed.URL, APIKeyEnv: "TEST_PROVIDER_KEY"})
		for _, f := range []string{"chat_completions", "anthropic_messages", "embeddings", "openai_responses", "batches", "message_batches", "containers", "vector_stores", "usage_analytics", "identity_inventory", "identity_management", "identity_details", "durable_queues", "quota_management", "durable_usage", "quota_finance", "budget_limits"} {
			c.Features[f] = true
		}
		c.Models = append(c.Models,
			config.Model{ID: "good", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "good-model"}}},
			config.Model{ID: "claude-alias", Capabilities: []string{"chat", "messages"}, Targets: []config.Target{{Provider: "a", Model: "good-model"}}},
			config.Model{ID: "coder", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "box", Model: "gpt-4.1-mini"}}},
			config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "embed", Model: "bow-64"}}})
		addTestTextPrices(c, "a", "good-model")
		addTestTextPrices(c, "box", "gpt-4.1-mini")
		addTestTextPrices(c, "embed", "bow-64")
	})
	if err := l.s.RefreshControl(t.Context()); err != nil {
		t.Fatal("the configuration of the test", err)
	}
	newKey := func(team string) (id, secret string) {
		t.Helper()
		got := l.asAdmin("POST", "/api/admin/keys", `{"alias":"k-`+corekit.RandomHex(4)+`","kind":"service_account","principal":"svc","team":"`+team+`","allowed_models":["good","claude-alias","coder","embed"],"scopes":["batches:write","route:chat","route:messages","route:responses","route:embeddings","vector_store:read","vector_store:write"]}`)
		var v struct {
			Key struct {
				ID string `json:"id"`
			} `json:"key"`
			Secret string `json:"secret"`
		}
		if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &v) != nil || v.Secret == "" {
			t.Fatal("key", got.Code, got.Body.String())
		}
		return v.Key.ID, v.Secret
	}
	globexKeyID, globexKey := newKey(l.globTeam)
	_, acmeKey := newKey(l.acmeTeam)
	call := func(bearer, method, path, contentType string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+bearer)
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		l.s.awaitAfterResponse(context.Background())
		return w
	}
	idOf := func(what string, w *httptest.ResponseRecorder) string {
		t.Helper()
		var o struct {
			ID string `json:"id"`
		}
		if w.Code >= 300 || json.Unmarshal(w.Body.Bytes(), &o) != nil || o.ID == "" {
			t.Fatal(what, w.Code, w.Body.String())
		}
		return o.ID
	}
	post := func(bearer, what, path, body string) string {
		t.Helper()
		return idOf(what, call(bearer, "POST", path, "application/json", []byte(body)))
	}
	upload := func(bearer, purpose, name, content string) string {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("purpose", purpose)
		fw, _ := mw.CreateFormFile("file", name)
		_, _ = fw.Write([]byte(content))
		_ = mw.Close()
		return idOf("upload "+name, call(bearer, "POST", "/v1/files", mw.FormDataContentType(), buf.Bytes()))
	}
	line := `{"custom_id":"one","method":"POST","url":"/v1/chat/completions","body":{"model":"good","messages":[{"role":"user","content":"hello globex"}]}}`
	// Globex's records.
	input := upload(globexKey, "batch", "in.jsonl", line)
	batch := post(globexKey, "batch", "/v1/batches", `{"input_file_id":"`+input+`","endpoint":"/v1/chat/completions","completion_window":"24h"}`)
	messages := post(globexKey, "message batch", "/v1/messages/batches", `{"requests":[{"custom_id":"first","params":{"model":"claude-alias","max_tokens":64,"messages":[{"role":"user","content":"hello globex"}]}}]}`)
	data := upload(globexKey, "user_data", "data.csv", "globex,rows\n1,2\n")
	container := post(globexKey, "container", "/v1/containers", `{"name":"globex-box","model":"coder","file_ids":["`+data+`"]}`)
	var listed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if got := call(globexKey, "GET", "/v1/containers/"+container+"/files", "", nil); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &listed) != nil || len(listed.Data) != 1 {
		t.Fatal("container files", got.Code, got.Body.String())
	}
	containerFile := listed.Data[0].ID
	vector := post(globexKey, "vector store", "/v1/vector_stores", `{"name":"Globex handbook","embedding_model":"embed"}`)
	notes := upload(globexKey, "user_data", "notes.md", "# Globex\nGlobex deploys freeze on Fridays after noon.")
	post(globexKey, "vector store file", "/v1/vector_stores/"+vector+"/files", `{"file_id":"`+notes+`"}`)
	more := upload(globexKey, "user_data", "more.md", "# Globex\nGlobex pages the database team.")
	fileBatch := post(globexKey, "file batch", "/v1/vector_stores/"+vector+"/file_batches", `{"file_ids":["`+more+`"]}`)
	if got := call(globexKey, "GET", "/v1/vector_stores/"+vector+"/documents", "", nil); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &listed) != nil || len(listed.Data) == 0 {
		t.Fatal("vector store documents", got.Code, got.Body.String())
	}
	document := listed.Data[0].ID
	stored, err := l.db.GetVectorStore(t.Context(), vector, store.VectorScope{All: true})
	if err != nil {
		t.Fatal(err)
	}
	version := strconv.FormatInt(stored.Version, 10)
	// Acme's own file and store, for the calls that would join the two.
	acmeFile := upload(acmeKey, "user_data", "acme.md", "# Acme\nAcme notes.")
	acmeVector := post(acmeKey, "Acme's vector store", "/v1/vector_stores", `{"name":"Acme handbook","embedding_model":"embed"}`)

	other := func(id string) string {
		last := "0"
		if strings.HasSuffix(id, "0") {
			last = "1"
		}
		return id[:len(id)-1] + last
	}
	ids := []string{input, batch, messages, data, container, containerFile, vector, notes, more, fileBatch, document, globexKeyID}
	absent := func(text string) string {
		for _, id := range ids {
			text = strings.ReplaceAll(text, id, other(id))
		}
		return text
	}
	same := func(found, missing string) bool {
		for _, id := range ids {
			found, missing = strings.ReplaceAll(found, id, "ID"), strings.ReplaceAll(missing, other(id), "ID")
		}
		return found == missing
	}
	type request struct{ name, method, path, body string }
	v1, vs := "/v1", "/v1/vector_stores/"+vector
	reads := []request{
		{"file", "GET", v1 + "/files/" + input, ""},
		{"file content", "GET", v1 + "/files/" + input + "/content", ""},
		{"batch", "GET", v1 + "/batches/" + batch, ""},
		{"message batch", "GET", v1 + "/messages/batches/" + messages, ""},
		{"message batch results", "GET", v1 + "/messages/batches/" + messages + "/results", ""},
		{"container", "GET", v1 + "/containers/" + container, ""},
		{"container files", "GET", v1 + "/containers/" + container + "/files", ""},
		{"container file", "GET", v1 + "/containers/" + container + "/files/" + containerFile, ""},
		{"container file content", "GET", v1 + "/containers/" + container + "/files/" + containerFile + "/content", ""},
		{"vector store", "GET", vs, ""},
		{"vector store files", "GET", vs + "/files", ""},
		{"vector store file", "GET", vs + "/files/" + notes, ""},
		{"vector store documents", "GET", vs + "/documents", ""},
		{"vector store file batch", "GET", vs + "/file_batches/" + fileBatch, ""},
		{"vector store file batch files", "GET", vs + "/file_batches/" + fileBatch + "/files", ""},
		{"vector store search", "POST", vs + "/search", `{"query":"deploys freeze"}`},
	}
	// The batches run in the background: wait until Globex reads the
	// message batch's results, so every read below has its record.
	l.waitFor("the message batch's results", func() bool {
		return call(globexKey, "GET", v1+"/messages/batches/"+messages+"/results", "", nil).Code == 200
	})
	owner := func() {
		t.Helper()
		for _, c := range reads {
			own, missing := call(globexKey, c.method, c.path, "application/json", []byte(c.body)), call(globexKey, c.method, absent(c.path), "application/json", []byte(c.body))
			if own.Code != 200 || same(own.Body.String(), missing.Body.String()) {
				t.Errorf("%s: its own team's key does not read it, or reads it like a record that does not exist (the checks on the other organization would prove nothing): %d %s", c.name, own.Code, own.Body.String())
			}
		}
	}
	owner()
	// The calls that would change, delete or borrow a record of Globex.
	writes := []request{
		{"batch on another's file", "POST", v1 + "/batches", `{"input_file_id":"` + input + `","endpoint":"/v1/chat/completions","completion_window":"24h"}`},
		{"batch cancel", "POST", v1 + "/batches/" + batch + "/cancel", ""},
		{"message batch cancel", "POST", v1 + "/messages/batches/" + messages + "/cancel", ""},
		{"message batch delete", "DELETE", v1 + "/messages/batches/" + messages, ""},
		{"container with another's file", "POST", v1 + "/containers", `{"name":"acme-box","model":"coder","file_ids":["` + data + `"]}`},
		{"container file add", "POST", v1 + "/containers/" + container + "/files", `{"file_id":"` + acmeFile + `"}`},
		{"container file delete", "DELETE", v1 + "/containers/" + container + "/files/" + containerFile, ""},
		{"container delete", "DELETE", v1 + "/containers/" + container, ""},
		{"vector store file add", "POST", vs + "/files", `{"file_id":"` + acmeFile + `"}`},
		{"another's file into one's own store", "POST", "/v1/vector_stores/" + acmeVector + "/files", `{"file_id":"` + notes + `"}`},
		{"vector store document add", "POST", vs + "/documents", `{"title":"Acme","text":"Acme text"}`},
		{"vector store document delete", "DELETE", vs + "/documents/" + document, ""},
		{"vector store file batch", "POST", vs + "/file_batches", `{"file_ids":["` + acmeFile + `"]}`},
		{"vector store file batch cancel", "POST", vs + "/file_batches/" + fileBatch + "/cancel", ""},
		{"vector store file delete", "DELETE", vs + "/files/" + notes, ""},
		{"vector store delete", "DELETE", vs, ""},
		{"file delete", "DELETE", v1 + "/files/" + input, ""},
	}
	for _, c := range append(append([]request{}, reads...), writes...) {
		got, missing := call(acmeKey, c.method, c.path, "application/json", []byte(c.body)), call(acmeKey, c.method, absent(c.path), "application/json", []byte(absent(c.body)))
		if got.Code < 400 || got.Code != missing.Code || !same(got.Body.String(), missing.Body.String()) {
			t.Errorf("%s: a key of another organization is not answered as for a record that does not exist: %d %s (absent: %d %s)", c.name, got.Code, got.Body.String(), missing.Code, missing.Body.String())
		}
	}

	// The console: what its routes read and change by ID.
	admin := "/api/admin"
	console := []request{
		{"vector store documents", "GET", admin + "/vector-stores/" + vector + "/documents", ""},
		{"vector store sharing", "PUT", admin + "/vector-stores/" + vector + "/sharing", `{"shared_with":["` + l.acmeTeam + `"],"version":` + version + `}`},
		{"vector store document delete", "DELETE", admin + "/vector-stores/" + vector + "/documents/" + document, `{"version":` + version + `}`},
		{"vector store delete", "DELETE", admin + "/vector-stores/" + vector, `{"version":` + version + `}`},
		{"batch cancel", "POST", admin + "/batches/" + batch + "/cancel", "{}"},
		{"container delete", "DELETE", admin + "/containers/" + container, ""},
		{"key detail", "GET", admin + "/keys/" + globexKeyID + "/detail", ""},
		{"key auto-route usage", "GET", admin + "/keys/" + globexKeyID + "/auto-route-usage", ""},
		{"key savings", "GET", admin + "/keys/" + globexKeyID + "/savings", ""},
	}
	strangers := map[string][2]string{"a team administrator of another organization": {l.acmeUser, l.acmeUserCSRF}, "the administrator of another organization": {l.orgAdmin, l.orgAdminCSRF}}
	for _, c := range console {
		if c.method == "GET" {
			own, missing := adminGet(l.s, c.path, l.globexUser), adminGet(l.s, absent(c.path), l.globexUser)
			if own.Code != 200 || same(own.Body.String(), missing.Body.String()) {
				t.Errorf("console %s: its own team's administrator does not read it, or reads it like a record that does not exist: %d %s", c.name, own.Code, own.Body.String())
				continue
			}
		}
		for who, session := range strangers {
			got, missing := l.do(session[0], session[1], c.method, c.path, c.body), l.do(session[0], session[1], c.method, absent(c.path), c.body)
			if got.Code < 400 || got.Code != missing.Code || !same(got.Body.String(), missing.Body.String()) {
				t.Errorf("console %s: %s is not answered as for a record that does not exist: %d %s (absent: %d %s)", c.name, who, got.Code, got.Body.String(), missing.Code, missing.Body.String())
			}
		}
	}
	// Lists never name them either.
	for _, path := range []string{admin + "/vector-stores", admin + "/batches", admin + "/containers"} {
		for who, session := range strangers {
			if got := adminGet(l.s, path, session[0]); got.Code == 200 && (strings.Contains(got.Body.String(), vector) || strings.Contains(got.Body.String(), batch) || strings.Contains(got.Body.String(), container)) {
				t.Errorf("%s lists another organization's record to %s: %s", path, who, got.Body.String())
			}
		}
	}
	// Finance evidence and dead letters are not a team's or an
	// organization's to read at all: they are refused by role, whatever
	// the ID, to every scoped session, the record's own team included.
	for _, path := range []string{admin + "/quota-finance/evidence?reservation_id=res_0123456789abcdef", admin + "/queues/log_delivery/dead-letters/1", admin + "/queues/log_delivery/dead-letters"} {
		for who, cookie := range map[string]string{"a team administrator": l.acmeUser, "an organization administrator": l.orgAdmin, "another team administrator": l.globexUser} {
			if got := adminGet(l.s, path, cookie); got.Code != 403 {
				t.Errorf("%s answered %d to %s, want the role refusal: %s", path, got.Code, who, got.Body.String())
			}
		}
	}
	// Nothing above changed a record of Globex.
	owner()
	if got := adminGet(l.s, admin+"/vector-stores", l.globexUser); got.Code != 200 || !strings.Contains(got.Body.String(), vector) || strings.Contains(got.Body.String(), l.acmeTeam) {
		t.Errorf("Globex's store was changed or shared: %d %s", got.Code, got.Body.String())
	}
}
