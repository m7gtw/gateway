package mcpclient

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// hintsUpstream lists tools whose annotations are well formed, missing,
// misspelled or not an object at all; its second page proves the hints
// survive the cursor.
func hintsUpstream(t *testing.T) *Client {
	t.Helper()
	schema := map[string]any{"type": "object"}
	c, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Cursor string `json:"cursor"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		w.Header().Set("Mcp-Session-Id", "s1")
		switch q.Method {
		case "initialize":
			rpcResponse(w, q.ID, map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}}, false)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			if q.Params.Cursor == "" {
				rpcResponse(w, q.ID, map[string]any{"nextCursor": "p2", "tools": []any{
					map[string]any{"name": "read", "inputSchema": schema, "annotations": map[string]any{"readOnlyHint": true, "title": "Read"}},
					map[string]any{"name": "wipe", "inputSchema": schema, "annotations": map[string]any{"readOnlyHint": true, "destructiveHint": true}},
					map[string]any{"name": "write", "inputSchema": schema, "annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false}},
					map[string]any{"name": "plain", "inputSchema": schema},
				}}, false)
				return
			}
			rpcResponse(w, q.ID, map[string]any{"tools": []any{
				// Only the exact names count, as a host reads them.
				map[string]any{"name": "shout", "inputSchema": schema, "annotations": map[string]any{"ReadOnlyHint": true, "readonlyhint": true}},
				map[string]any{"name": "odd", "inputSchema": schema, "annotations": "read only"},
				map[string]any{"name": "loose", "inputSchema": schema, "annotations": map[string]any{"readOnlyHint": "true", "destructiveHint": nil}},
				map[string]any{"name": "late", "inputSchema": schema, "annotations": map[string]any{"readOnlyHint": true}},
			}}, false)
		}
	})
	if e := c.Initialize(context.Background()); e != nil {
		t.Fatal(e)
	}
	return c
}

// A session with SetHints reads each tool's readOnlyHint and
// destructiveHint as declared (absent, false or true) and nothing else;
// annotations it cannot read declare nothing and never cost the tool its
// place. A session without it leaves every hint absent.
func TestToolHintsAreReadOnlyWhenAsked(t *testing.T) {
	ctx := context.Background()
	want := map[string]Hints{
		"read":  {ReadOnly: HintTrue},
		"wipe":  {ReadOnly: HintTrue, Destructive: HintTrue},
		"write": {ReadOnly: HintFalse, Destructive: HintFalse},
		"plain": {}, "shout": {}, "odd": {}, "loose": {},
		"late": {ReadOnly: HintTrue},
	}
	hinted := hintsUpstream(t)
	hinted.SetHints(true)
	tools, e := hinted.Tools(ctx)
	if e != nil || len(tools) != len(want) {
		t.Fatal(len(tools), e)
	}
	for _, tool := range tools {
		if tool.Hints() != want[tool.Name] {
			t.Fatalf("%s: %+v, want %+v", tool.Name, tool.Hints(), want[tool.Name])
		}
		if tool.schema == nil {
			t.Fatal("a hinted tool lost its schema", tool.Name)
		}
	}
	plain := hintsUpstream(t)
	tools, e = plain.Tools(ctx)
	if e != nil || len(tools) != len(want) {
		t.Fatal(len(tools), e)
	}
	for _, tool := range tools {
		if tool.Hints() != (Hints{}) {
			t.Fatal("a session without SetHints read annotations", tool.Name)
		}
	}
	// The hints are written back as the booleans they were, an absent
	// one left out.
	raw, _ := json.Marshal(Hints{ReadOnly: HintTrue, Destructive: HintFalse})
	if string(raw) != `{"readOnlyHint":true,"destructiveHint":false}` {
		t.Fatal(string(raw))
	}
	if raw, _ := json.Marshal(Hints{ReadOnly: HintTrue}); string(raw) != `{"readOnlyHint":true}` {
		t.Fatal(string(raw))
	}
	var back Hints
	if json.Unmarshal([]byte(`{"readOnlyHint":true,"destructiveHint":false}`), &back) != nil || back != (Hints{ReadOnly: HintTrue, Destructive: HintFalse}) {
		t.Fatal(back)
	}
}

// The hints read from a page decoded in one pass are those of the tool the
// decoder took, read on its own by exact names, as a listing read them when
// each tool was decoded apart: seeded pages with every spelling of
// annotations and of the hints, repeats, odd values, escapes and a repeated
// or respelled tools member.
func TestPageHintsMatchPerToolReading(t *testing.T) {
	r := rand.New(rand.NewPCG(13, 17))
	pick := func(items ...string) string { return items[r.IntN(len(items))] }
	space := func() string { return pick("", "", " ", "\n\t ") }
	object := func(members []string) string {
		r.Shuffle(len(members), func(i, j int) { members[i], members[j] = members[j], members[i] })
		out := "{" + space()
		for i, m := range members {
			if i > 0 {
				out += space() + "," + space()
			}
			out += m
		}
		return out + space() + "}"
	}
	hintKeys := []string{`"readOnlyHint"`, `"readOnlyHint"`, `"ReadOnlyHint"`, `"destructiveHint"`, `"destructiveHint"`, `"DestructiveHint"`, `"read\u004fnlyHint"`, `"title"`}
	hintValues := []string{`true`, `false`, `true`, `null`, `"true"`, `1`, `{"readOnlyHint":true}`, `"}\"{,"`}
	annotations := func() string {
		if r.IntN(6) == 0 {
			return pick(`"read only"`, `null`, `[{"readOnlyHint":true}]`, `7`)
		}
		members := []string{}
		for n := r.IntN(4); n > 0; n-- {
			members = append(members, pick(hintKeys...)+space()+":"+space()+pick(hintValues...))
		}
		return object(members)
	}
	tool := func(i int) string {
		members := []string{`"name":"tool_` + strconv.Itoa(i) + `"`, `"inputSchema":` + pick(`{"type":"object"}`, `{"type":"object","properties":{"annotations":{"type":"object"}}}`)}
		for n := r.IntN(3); n > 0; n-- {
			members = append(members, pick(`"annotations"`, `"annotations"`, `"Annotations"`, `"annot\u0061tions"`)+space()+":"+space()+annotations())
		}
		return object(members)
	}
	array := func(first int) string {
		items := []string{}
		for i := r.IntN(4) + 1; i > 0; i-- {
			items = append(items, tool(first+i))
		}
		return "[" + space() + strings.Join(items, space()+","+space()) + space() + "]"
	}
	for run := 0; run < 5000; run++ {
		members := []string{`"tools":` + space() + array(0)}
		switch r.IntN(10) {
		case 0:
			members = append(members, `"tools":`+array(10))
		case 1:
			members = append(members, pick(`"Tools"`, `"TOOLS"`, `"tools"`)+":"+array(20))
		case 2:
			members = []string{`"Tools":` + array(30)}
		}
		if r.IntN(2) == 0 {
			members = append(members, `"nextCursor":"c"`)
		}
		page := []byte(object(members))
		var got toolsPage
		if e := decodeToolsPage(page, &got); e != nil {
			t.Fatalf("page %s: %v", page, e)
		}
		var want struct {
			Tools []json.RawMessage `json:"tools"`
		}
		if e := json.Unmarshal(page, &want); e != nil || len(want.Tools) != len(got.Tools) {
			t.Fatalf("page %s: %v", page, e)
		}
		if e := readPageHints(page, got.Tools); e != nil {
			t.Fatalf("page %s: %v", page, e)
		}
		for i, tool := range got.Tools {
			if w := readHints(want.Tools[i]); tool.Hints() != w {
				t.Fatalf("page %s, tool %d: %+v, want %+v", page, i, tool.Hints(), w)
			}
		}
	}
}
