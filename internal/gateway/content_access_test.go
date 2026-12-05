package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// The content ladder as a rule: every built-in role, a custom
// ceiling, the content:read grant, membership roles and two organizations,
// through the one function every surface asks.
func TestContentAccessLadder(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}}
	const acme, globex = "team_acme", "team_globex"
	named := func(role string, teams ...string) adminSession {
		return adminSession{Role: role, UserID: "usr_" + role, TeamIDs: teams, AdminTeamIDs: teams}
	}
	all := contentAccess{Structure: true, Sent: true, Reasoning: true, Media: true, Received: true}
	sent := contentAccess{Structure: true, Sent: true, Reasoning: true, Media: true}
	structure := contentAccess{Structure: true}
	orgAdmin := named("team_admin", acme)
	orgAdmin.OrganizationID = "org_acme"
	custom := func(role string, perms ...string) adminSession {
		s := named(role, acme)
		s.CustomRoleID, s.CustomPermissions = "ceiling", perms
		return s
	}
	for _, tc := range []struct {
		name    string
		session adminSession
		grant   *store.ContentReader
		team    string
		want    contentAccess
		level   string
	}{
		// The built-in roles, top down.
		{"admin reads everything of every team", named("admin"), nil, acme, all, "received"},
		{"admin reads the other organization too: it is the gateway's", named("admin"), nil, globex, all, "received"},
		{"organization admin reads everything inside its organization", orgAdmin, nil, acme, all, "received"},
		{"organization admin reads nothing of another organization", orgAdmin, nil, globex, contentAccess{}, "none"},
		{"team administrator reads the sent view, reasoning and media", named("team_admin", acme), nil, acme, sent, "sent"},
		{"team administrator reads nothing of another team", named("team_admin", acme), nil, globex, contentAccess{}, "none"},
		{"operator reads structure of every team, and no content", named("operator"), nil, globex, structure, "structure"},
		{"team viewer reads structure", named("team_viewer", acme), nil, acme, structure, "structure"},
		{"user reads structure", named("user", acme), nil, acme, structure, "structure"},
		{"user reads nothing of another team", named("user", acme), nil, globex, contentAccess{}, "none"},
		{"viewer reads structure of every team", named("viewer"), nil, globex, structure, "structure"},
		{"an unknown role reads nothing", named("auditor", acme), nil, acme, contentAccess{}, "none"},
		{"a customer credential reads nothing", adminSession{Role: customerCredentialRole, Bearer: true, CredentialID: "cred", TeamIDs: []string{acme}}, nil, acme, contentAccess{}, "none"},
		// A shared token names nobody: never the received view.
		{"the bootstrap administrator never reads the received view", adminSession{Role: "admin"}, nil, acme, sent, "sent"},
		{"the shared admin Bearer token never reads the received view", adminSession{Role: "admin", Bearer: true}, nil, acme, sent, "sent"},
		{"the shared viewer token reads structure", adminSession{Role: "viewer"}, nil, acme, structure, "structure"},
		// A custom ceiling keeps or withholds each permission; it never adds.
		{"a ceiling that allows only structure", custom("team_admin", "session:read", permContentStructure), nil, acme, structure, "structure"},
		{"a ceiling that keeps the sent view as text", custom("team_admin", permContentStructure, permContentSent), nil, acme, contentAccess{Structure: true, Sent: true}, "text"},
		{"a ceiling without any content permission", custom("team_admin", "session:read", "logs:read"), nil, acme, contentAccess{}, "none"},
		{"a ceiling cannot add the received view to a team administrator", custom("team_admin", permContentStructure, permContentReceived), nil, acme, structure, "structure"},
		{"a ceiling cannot add the sent view to a viewer", custom("viewer", permContentStructure, permContentSent), nil, acme, structure, "structure"},
		{"a ceiling cannot add the sent view to an operator", custom("operator", permContentStructure, permContentSent, permContentReasoning), nil, globex, structure, "structure"},
		{"a grant raises an operator for its team", named("operator"), &store.ContentReader{UserID: "usr_operator", Teams: []string{acme}}, acme, all, "received"},
		// The content:read grant carries all five for its teams.
		{"a grant raises a viewer for its team", named("viewer"), &store.ContentReader{UserID: "usr_viewer", Teams: []string{acme}}, acme, all, "received"},
		{"a grant does not reach a team it does not name", named("viewer"), &store.ContentReader{UserID: "usr_viewer", Teams: []string{acme}}, globex, structure, "structure"},
		{"a grant for every team", named("viewer"), &store.ContentReader{UserID: "usr_viewer", AllTeams: true}, globex, all, "received"},
		{"a grant raises a team administrator to the received view", named("team_admin", acme), &store.ContentReader{UserID: "usr_team_admin", Teams: []string{acme}}, acme, all, "received"},
		{"a grant never takes a team role outside its teams", named("team_admin", acme), &store.ContentReader{UserID: "usr_team_admin", AllTeams: true}, globex, contentAccess{}, "none"},
		{"a grant never takes an organization admin outside its organization", orgAdmin, &store.ContentReader{UserID: orgAdmin.UserID, Teams: []string{globex}}, globex, contentAccess{}, "none"},
		{"another user's grant gives nothing", named("viewer"), &store.ContentReader{UserID: "usr_other", AllTeams: true}, acme, structure, "structure"},
		{"a grant does not raise a custom ceiling", custom("team_admin", permContentStructure), &store.ContentReader{UserID: "usr_team_admin", Teams: []string{acme}}, acme, structure, "structure"},
		{"a grant does not raise a shared token", adminSession{Role: "viewer"}, &store.ContentReader{AllTeams: true}, acme, structure, "structure"},
		{"no team, no access", named("admin"), nil, "", contentAccess{}, "none"},
	} {
		got := contentAccessFor(c, tc.session, tc.grant, tc.team)
		if got != tc.want || got.Level() != tc.level {
			t.Errorf("%s: got %+v (%s), want %+v (%s)", tc.name, got, got.Level(), tc.want, tc.level)
		}
	}

	// membership_roles: administering one team and belonging to another.
	members := &config.Config{Features: map[string]bool{"membership_roles": true}}
	mixed := adminSession{Role: "team_admin", UserID: "usr_mixed", TeamIDs: []string{acme, "team_other"}, AdminTeamIDs: []string{acme}}
	if got := contentAccessFor(members, mixed, nil, acme); got != sent {
		t.Error("an administered team gives the administrator's share", got)
	}
	if got := contentAccessFor(members, mixed, nil, "team_other"); got != structure {
		t.Error("a team one only belongs to gives the member's share", got)
	}

	// contentTeams agrees with the function it is built on.
	reads := func(a contentAccess) bool { return a.Sent }
	if all, teams := contentTeams(c, named("admin"), nil, reads); !all || len(teams) != 0 {
		t.Error("admin reads every team", all, teams)
	}
	if all, teams := contentTeams(c, named("viewer"), &store.ContentReader{UserID: "usr_viewer", Teams: []string{acme}}, reads); all || len(teams) != 1 || teams[0] != acme {
		t.Error("a viewer with a grant reads the grant's team", all, teams)
	}
	if all, teams := contentTeams(c, orgAdmin, &store.ContentReader{UserID: orgAdmin.UserID, Teams: []string{globex}}, reads); all || len(teams) != 1 || teams[0] != acme {
		t.Error("an organization admin reads its own teams only", all, teams)
	}
	if all, teams := contentTeams(c, named("viewer"), nil, reads); all || len(teams) != 0 {
		t.Error("a viewer reads no content", all, teams)
	}
}

// Every built-in role holds exactly its rung, and the ladder only goes
// down: a role never holds a content permission the role above it lacks.
func TestContentLadderBundles(t *testing.T) {
	want := map[string][]string{
		"admin":       contentPermissions,
		"org_admin":   contentPermissions,
		"team_admin":  {permContentStructure, permContentSent, permContentReasoning, permContentMedia},
		"operator":    {permContentStructure},
		"team_viewer": {permContentStructure},
		"user":        {permContentStructure},
		"viewer":      {permContentStructure},
	}
	ladder := contentLadder()
	if len(ladder) != len(want) {
		t.Fatal("ladder roles", ladder)
	}
	previous := len(contentPermissions)
	for _, rung := range ladder {
		role, held := rung["role"].(string), rung["permissions"].([]string)
		if strings.Join(held, ",") != strings.Join(want[role], ",") {
			t.Errorf("%s holds %v, want %v", role, held, want[role])
		}
		if len(held) > previous {
			t.Errorf("%s holds more than the role above it", role)
		}
		previous = len(held)
	}
	// The custom catalog offers each content permission only to the bases
	// that hold it: a ceiling restricts, it never grants.
	for _, p := range config.CustomRolePermissionCatalog() {
		if !strings.HasPrefix(p.ID, "content_") {
			continue
		}
		for _, base := range p.BaseRoles {
			if !consolePermissions(base)[p.ID] {
				t.Errorf("the custom catalog offers %s to %s, which does not hold it", p.ID, base)
			}
		}
	}
	if config.CustomRolePermissionAllowed("team_admin", permContentReceived) || config.CustomRolePermissionAllowed("viewer", permContentSent) || !config.CustomRolePermissionAllowed("team_admin", permContentMedia) || !config.CustomRolePermissionAllowed("user", permContentStructure) || config.CustomRolePermissionAllowed("operator", permContentSent) || !config.CustomRolePermissionAllowed("operator", permContentStructure) {
		t.Error("custom catalog content permissions")
	}
	// The grant's own name is never a role's or a ceiling's.
	for _, role := range []string{"admin", "viewer", "operator", "team_admin", "team_viewer", "user"} {
		if consolePermissions(role)[contentReadPermission] {
			t.Error(role, "holds content:read")
		}
	}
}

func TestContentPartsProjection(t *testing.T) {
	input := json.RawMessage(`[{"role":"system","content":"be brief"},{"role":"user","content":[{"type":"text","text":"what is this?"},{"type":"image_url","image_url":{"url":"gateway-media:cm_0123456789abcdef0123456789abcdef"}},{"type":"input_audio","input_audio":{"data":"gateway-media:cm_1123456789abcdef0123456789abcdef","format":"wav"}}]},{"role":"assistant","content":"a cat","reasoning_content":"it has whiskers"},{"role":"user","parts":[{"text":"and this"},{"inlineData":{"mimeType":"image/png","data":"QUJD"}},{"text":"hmm","thought":true}]}]`)
	text := string(projectMessages(input, contentAccess{Structure: true, Sent: true}))
	for _, leaked := range []string{"gateway-media:", "whiskers", "QUJD", "hmm"} {
		if strings.Contains(text, leaked) {
			t.Fatal("the text projection leaks", leaked, text)
		}
	}
	for _, kept := range []string{"be brief", "what is this?", "a cat", "and this", `"kind":"media"`, `"kind":"reasoning"`} {
		if !strings.Contains(text, kept) {
			t.Fatal("the text projection lost", kept, text)
		}
	}
	withMedia := string(projectMessages(input, contentAccess{Sent: true, Media: true}))
	if !strings.Contains(withMedia, "gateway-media:cm_0123") || !strings.Contains(withMedia, "QUJD") || strings.Contains(withMedia, "whiskers") {
		t.Fatal("media without reasoning", withMedia)
	}
	if got := projectMessages(input, contentAccess{Sent: true, Media: true, Reasoning: true}); string(got) != string(input) {
		t.Fatal("the full projection changes the list")
	}
	if got := string(projectMessages(json.RawMessage(`not json`), contentAccess{Sent: true})); got != "[]" {
		t.Fatal("an unreadable list shows nothing", got)
	}
}

// The projection is an allowlist: what it does not know is withheld.
func TestContentProjectionWithholdsTheUnknown(t *testing.T) {
	input := json.RawMessage(`[{"role":"assistant","content":"kept answer","thinking":"LEAK-A","reasoning_details":[{"type":"reasoning.text","text":"LEAK-B"}],"metadata":{"note":"LEAK-C"},"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"kept args\"}"}}]},{"type":"reasoning","summary":[{"type":"summary_text","text":"LEAK-D"}],"encrypted_content":"LEAK-E"},{"role":"user","content":[{"type":"text","text":"kept question","cache_control":{"x":"LEAK-F"}},{"type":"brand_new_part","payload":"LEAK-G"},{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"kept result"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"LEAK-H"}}]}]},{"type":"function_call","name":"go","arguments":"{\"kept\":1}","call_id":"c1"},{"type":"function_call_output","call_id":"c1","output":"kept output"},{"role":"model","parts":[{"text":"kept part"},{"executableCode":{"code":"LEAK-I"}},{"functionCall":{"name":"f","args":{"p":"kept arg","img":"data:image/png;base64,LEAKJ"}}}]}]`)
	text := string(projectMessages(input, contentAccess{Structure: true, Sent: true}))
	if strings.Contains(text, "LEAK") {
		t.Fatal("the text projection shows something it does not know to be text", text)
	}
	for _, kept := range []string{"kept answer", "kept args", "kept question", "kept result", "kept output", "kept part", "kept arg", `\"kept\":1`, `"kind":"reasoning"`, `"kind":"media"`, `"kind":"other"`, "lookup", "call_1"} {
		if !strings.Contains(text, kept) {
			t.Fatal("the text projection lost", kept, text)
		}
	}
	// With the reasoning permission the reasoning comes back, the media and
	// the unknown stay withheld.
	withReasoning := string(projectMessages(input, contentAccess{Sent: true, Reasoning: true}))
	for _, shown := range []string{"LEAK-A", "LEAK-B", "LEAK-D"} {
		if !strings.Contains(withReasoning, shown) {
			t.Fatal("reasoning withheld from its reader", shown)
		}
	}
	for _, hidden := range []string{"LEAK-C", "LEAK-G", "LEAK-H", "LEAK-I", "LEAKJ"} {
		if strings.Contains(withReasoning, hidden) {
			t.Fatal("a reader of reasoning was shown", hidden)
		}
	}
	// Not a list: nothing.
	if got := string(projectMessages(json.RawMessage(`{"role":"user","content":"x"}`), contentAccess{Sent: true})); got != "[]" {
		t.Fatal("a value that is not a list of messages", got)
	}
	// A dataset item: text and tool traffic, with a text part where
	// something was left out, and no reference to an attachment.
	item := string(importedMessages(json.RawMessage(`[{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"gateway-media:cm_0123456789abcdef0123456789abcdef"}}]},{"role":"assistant","content":"a cat","reasoning_content":"LEAK"}]`)))
	if strings.Contains(item, "gateway-media") || strings.Contains(item, "LEAK") || strings.Contains(item, "withheld") || !strings.Contains(item, `{"text":"[media not imported]","type":"text"}`) || !strings.Contains(item, "a cat") {
		t.Fatal("dataset item", item)
	}
	plain := json.RawMessage(`[{"role":"user","content":"just text"}]`)
	if got := importedMessages(plain); string(got) != `[{"content":"just text","role":"user"}]` {
		t.Fatal("a text conversation imported", string(got))
	}
	if !evaltypes.MayHoldReasoning([]byte(`[{"role":"assistant","reasoning_content":"x"}]`)) || evaltypes.MayHoldReasoning([]byte(`[{"role":"user","content":"hello"}]`)) {
		t.Fatal("reasoning precheck")
	}
}

func TestContentMediaExtraction(t *testing.T) {
	png := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="
	body := `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + png + `"}},{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"wav"}},{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"/9j/4A=="}},{"inlineData":{"mimeType":"image/webp","data":"UklGRg=="}},{"type":"file","file":{"file_data":"data:application/pdf;base64,JVBERg=="}}]}],"n":1.50}`
	out, media := extractMedia([]byte(body), "request", config.ContentMediaLimits{MaxItems: 3, MaxItemBytes: 1 << 10}, 0)
	if len(media) != 4 {
		t.Fatal("images and audio taken, the PDF left", len(media), string(out))
	}
	if strings.Contains(string(out), png) || strings.Contains(string(out), "UklGRg==") || !strings.Contains(string(out), "JVBERg==") || !strings.Contains(string(out), `"n":1.50`) || !strings.Contains(string(out), `"text":"look"`) {
		t.Fatal("the body keeps the text, the numbers and what is not media", string(out))
	}
	stored := 0
	for _, m := range media {
		if !strings.Contains(string(out), contentMediaScheme+m.ref.ID) || len(m.ref.SHA256) != 64 || m.ref.Bytes == 0 || m.ref.Source != "request" {
			t.Fatal("reference", m.ref, string(out))
		}
		if m.ref.Stored {
			stored++
		} else if m.ref.Reason != "record_limit" || m.data != nil {
			t.Fatal("over the record limit", m.ref)
		}
	}
	if stored != 3 {
		t.Fatal("max_items", stored)
	}
	// One item over its bound is named and not stored, never cut.
	_, media = extractMedia([]byte(body), "request", config.ContentMediaLimits{MaxItems: 8, MaxItemBytes: 1 << 10}, 0)
	_, small := extractMedia([]byte(`{"a":"data:image/png;base64,`+strings.Repeat("QUJD", 600)+`"}`), "request", config.ContentMediaLimits{MaxItems: 8, MaxItemBytes: 1 << 10}, 0)
	if len(media) != 4 || len(small) != 1 || small[0].ref.Stored || small[0].ref.Reason != "item_too_large" || small[0].ref.Bytes != 1800 {
		t.Fatal("max_item_bytes", small)
	}
	// A type that is not a plain image or audio type stays in the body: it
	// comes from the client and is never written or spliced anywhere.
	for _, odd := range []string{`{"a":"data:image/png\u0000;base64,QUJD"}`, `{"a":{"data":"QUJD","media_type":"image/png\"x"}}`, `{"a":"data:image/svg+xml<x;base64,QUJD"}`, `{"a":"data:text/html;base64,QUJD"}`} {
		if out, media := extractMedia([]byte(odd), "request", config.ContentMediaLimits{}, 0); len(media) != 0 || string(out) != odd {
			t.Fatal("an odd media type was taken", odd, len(media))
		}
	}
	if _, media := extractMedia([]byte(`{"input_audio":{"data":"UklGRg==","format":"wav\u0000"}}`), "request", config.ContentMediaLimits{}, 0); len(media) != 1 || media[0].ref.ContentType != "audio/unknown" {
		t.Fatal("an audio format that is not an identifier", media)
	}
	if small[0].ref.SHA256 != "" || small[0].data != nil {
		t.Fatal("an oversized attachment was decoded", small[0].ref)
	}
	// One attachment for a part with two type fields.
	if _, media := extractMedia([]byte(`{"type":"base64","data":"QUJD","media_type":"image/png","mime_type":"image/png"}`), "request", config.ContentMediaLimits{}, 0); len(media) != 1 {
		t.Fatal("a part with two type fields", len(media))
	}
	// A body of thousands of attachments is searched for a bounded number.
	var many strings.Builder
	many.WriteString(`{"parts":[`)
	for i := 0; i < 500; i++ {
		if i > 0 {
			many.WriteString(",")
		}
		many.WriteString(`{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD"}}`)
	}
	many.WriteString(`]}`)
	out, media = extractMedia([]byte(many.String()), "request", config.ContentMediaLimits{}, 0)
	if len(media) != contentMediaMaxRefs || strings.Count(string(out), "data:image/png") != 500-contentMediaMaxRefs {
		t.Fatal("references are not bounded", len(media))
	}
	// An answer: Chat Completions audio and a generated image.
	answer := `{"choices":[{"message":{"role":"assistant","content":null,"audio":{"id":"a1","data":"UklGRg==","transcript":"hello"}}}],"output":[{"type":"image_generation_call","result":"` + png + `"}]}`
	out, media = extractMedia([]byte(answer), "response", config.ContentMediaLimits{}, 0)
	if len(media) != 2 || strings.Contains(string(out), png) || !strings.Contains(string(out), "hello") {
		t.Fatal("answer media", len(media), string(out))
	}
	// Text alone is returned as it was, byte for byte.
	plain := []byte(`{"messages":[{"role":"user","content":"no media, <b>html</b> & such"}]}`)
	if out, media := extractMedia(plain, "request", config.ContentMediaLimits{}, 0); len(media) != 0 || string(out) != string(plain) {
		t.Fatal("a text body changed")
	}
}

func TestStreamAndAnswerReasoning(t *testing.T) {
	for _, tc := range []struct{ event, text, reasoning string }{
		{`{"choices":[{"delta":{"content":"hi"}}]}`, "hi", ""},
		{`{"choices":[{"delta":{"reasoning_content":"think"}}]}`, "", "think"},
		{`{"choices":[{"delta":{"reasoning":"think2"}}]}`, "", "think2"},
		{`{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"hmm"}}`, "", "hmm"},
		{`{"type":"content_block_delta","delta":{"type":"text_delta","text":"yes"}}`, "yes", ""},
		{`{"type":"response.reasoning_summary_text.delta","delta":"sum"}`, "", "sum"},
		{`{"type":"response.reasoning_text.delta","delta":"raw"}`, "", "raw"},
		{`{"type":"response.output_text.delta","delta":"out"}`, "out", ""},
		{`{"candidates":[{"content":{"parts":[{"text":"plan","thought":true},{"text":"answer"}]}}]}`, "answer", "plan"},
	} {
		text, reasoning, ok := streamDelta([]byte(tc.event))
		if !ok || text != tc.text || reasoning != tc.reasoning {
			t.Errorf("%s: %q %q %v", tc.event, text, reasoning, ok)
		}
	}
	for _, tc := range []struct{ operation, body, want string }{
		{"chat", `{"choices":[{"message":{"content":"a","reasoning_content":"r1"}}]}`, "r1"},
		{"chat", `{"choices":[{"message":{"content":"a","reasoning":"r2"}}]}`, "r2"},
		{"messages", `{"content":[{"type":"thinking","thinking":"r3"},{"type":"text","text":"a"}]}`, "r3"},
		{"responses", `{"output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"r4"}]},{"type":"message","content":[{"type":"output_text","text":"a"}]}]}`, "r4"},
		{"generate_content", `{"candidates":[{"content":{"parts":[{"text":"r5","thought":true},{"text":"a"}]}}]}`, "r5"},
		{"chat", `{"choices":[{"message":{"content":"a"}}]}`, ""},
	} {
		if got := answerReasoning(tc.operation, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: %q", tc.operation, got)
		}
		if text := answerText(tc.operation, []byte(tc.body)); text != "a" {
			t.Errorf("%s: the answer's text is %q", tc.operation, text)
		}
	}
}

func TestSpanStructureShape(t *testing.T) {
	decode := func(raw string) map[string]json.RawMessage {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	st := structureOf("chat", decode(`{"messages":[{"role":"system","content":"secret system text"},{"role":"user","content":[{"type":"text","text":"secret question"},{"type":"image_url","image_url":{"url":"https://x/y.png"}},{"type":"input_audio","input_audio":{"data":"x","format":"wav"}}]},{"role":"assistant","tool_calls":[{"function":{"name":"lookup","arguments":"{\"q\":\"secret arg\"}"}}]},{"role":"tool","content":"secret result"},{"role":"weird","content":"x"}],"tools":[{"type":"function","function":{"name":"lookup"}},{"type":"function","function":{"name":"bad name with spaces"}}]}`))
	raw, _ := json.Marshal(st)
	if st.Messages != 5 || st.Roles != "suato" || st.RoleCounts["other"] != 1 || st.ToolsDeclared != 2 || len(st.ToolNames) != 1 || st.ToolNames[0] != "lookup" || st.ToolCalls != 1 || st.ToolCallNames[0] != "lookup" || st.Attachments["image"] != 1 || st.Attachments["audio"] != 1 {
		t.Fatal("chat shape", string(raw))
	}
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "spaces") {
		t.Fatal("the structure holds text", string(raw))
	}
	if st := structureOf("messages", decode(`{"system":"s","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"x"}}]},{"role":"assistant","content":[{"type":"tool_use","name":"calc","input":{}}]}],"tools":[{"name":"calc"}]}`)); st.Roles != "sua" || st.ToolCalls != 1 || st.ToolNames[0] != "calc" || st.Attachments["image"] != 1 {
		t.Fatal("messages shape", st)
	}
	if st := structureOf("responses", decode(`{"instructions":"i","input":[{"role":"user","content":[{"type":"input_image","image_url":"x"}]},{"type":"function_call","name":"go"},{"type":"function_call_output","output":"x"}],"tools":[{"type":"function","name":"go"}]}`)); st.Roles != "suat" || st.ToolCalls != 1 || st.ToolsDeclared != 1 || st.Attachments["image"] != 1 {
		t.Fatal("responses shape", st)
	}
	if st := structureOf("responses", decode(`{"input":"just text"}`)); st.Roles != "u" || st.Messages != 1 {
		t.Fatal("responses string input", st)
	}
	if st := structureOf("generate_content", decode(`{"systemInstruction":{"parts":[{"text":"s"}]},"contents":[{"role":"user","parts":[{"text":"q"},{"inlineData":{"mimeType":"audio/wav","data":"x"}}]},{"role":"model","parts":[{"functionCall":{"name":"f"}}]}],"tools":[{"functionDeclarations":[{"name":"f"},{"name":"g"}]}]}`)); st.Roles != "sua" || st.ToolsDeclared != 2 || st.ToolCalls != 1 || st.Attachments["audio"] != 1 {
		t.Fatal("generateContent shape", st)
	}
	// Bounded: a long conversation and many tools stay small.
	var b strings.Builder
	b.WriteString(`{"messages":[`)
	for i := 0; i < 200; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"role":"user","content":"x"}`)
	}
	b.WriteString(`],"tools":[`)
	for i := 0; i < 100; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"type":"function","function":{"name":"tool_` + strings.Repeat("a", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `"}}`)
	}
	b.WriteString(`]}`)
	st = structureOf("chat", decode(b.String()))
	raw, _ = json.Marshal(st)
	if st.Messages != 200 || len(st.Roles) != structureMaxRoles+1 || !strings.HasSuffix(st.Roles, "+") || st.ToolsDeclared != 100 || len(st.ToolNames) != structureMaxToolNames || len(raw) > 2048 {
		t.Fatal("bounds", len(raw), string(raw))
	}
}
