package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// agentFixture is one request a real client sent to a local capture server
// (docs/agent-recognition.md says how they were taken), cut down to what
// recognition reads.
type agentFixture struct {
	Client  string                     `json:"client"`
	Version string                     `json:"version"`
	Path    string                     `json:"path"`
	Headers map[string]string          `json:"headers"`
	Body    map[string]json.RawMessage `json:"body"`
}

func loadAgentFixture(t testing.TB, name string) (http.Header, string, map[string]json.RawMessage) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "agent_clients", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var f agentFixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	for k, v := range f.Headers {
		h.Set(k, v)
	}
	dialect := ""
	switch {
	case strings.HasSuffix(f.Path, "/messages"):
		dialect = "messages"
	case strings.HasSuffix(f.Path, "/responses"):
		dialect = "responses"
	case strings.HasSuffix(f.Path, "/chat/completions"):
		dialect = "chat"
	case strings.Contains(f.Path, "enerateContent"):
		dialect = "generate_content"
	default:
		t.Fatalf("fixture %s: unknown path %s", name, f.Path)
	}
	return h, dialect, f.Body
}

var testAgentKey = []byte("0123456789abcdef0123456789abcdef")
var testAgentScope = agentScope{organization: "org-a", team: "team-a", keyID: "key-a"}

func recognizeFixture(t testing.TB, name string, cfg *config.AgentRecognitionConfig) *agentRun {
	h, dialect, body := loadAgentFixture(t, name)
	if cfg == nil {
		cfg = &config.AgentRecognitionConfig{}
	}
	return recognizeAgentRun(cfg, testAgentKey, testAgentScope, h, dialect, body, "")
}

// Every fixture, as the shipped rules read it. The fixtures are requests
// real clients sent; a change here is a change of what a client's traffic
// is recognized as.
func TestRecognizeAgentRunFromCapturedRequests(t *testing.T) {
	type want struct {
		client, basis                 string
		run, runBasis                 string
		parent                        string
		class                         string
		turn                          int
		turnStart, compacted, hasTask bool
		tools                         []string
		spawns                        int
		agentType                     string
	}
	const (
		claudeA = "0f025c3f-1934-47ed-9a4e-5e16e68e1d95"
		claudeB = "5d07fafa-aab3-41f4-acf6-e15afe349e63"
		codexA  = "01a210c7-b6c9-7762-bf45-f47b6f4b5e3f"
		codexB  = "01a210c8-8edf-7ab2-a7af-eb7915ca7a59"
		codexC  = "01a210c8-a2ff-70c3-87df-8f29a8cfd17c"
		openA   = "ses_def35a11fffep65bPwavVjPQjQ"
		openB   = "ses_def341215ffeEj4hndEUvTfgjj"
		openC   = "ses_def35df79ffeFv16TWzzuSN2GO"
		piA     = "01a210cc-51c7-7078-bbfe-8589754377f5"
	)
	cases := map[string]want{
		"claude-code-first-request-default-headers":  {client: "claude-code", basis: "user_agent", run: "7cb36c8c-bc5e-4dc0-aef8-5af419fa205e", runBasis: "client", class: "main", turn: 1, turnStart: true, hasTask: true},
		"claude-code-first-request-hint-headers":     {client: "claude-code", basis: "user_agent", run: claudeA, runBasis: "client", class: "main", turn: 1, turnStart: true, hasTask: true},
		"claude-code-tool-step":                      {client: "claude-code", basis: "user_agent", run: claudeA, runBasis: "client", class: "main", turn: 1, hasTask: true, tools: []string{"Bash"}},
		"claude-code-continue-second-prompt":         {client: "claude-code", basis: "user_agent", run: claudeA, runBasis: "client", class: "main", turn: 2, turnStart: true, hasTask: true},
		"claude-code-main-after-agent-spawn":         {client: "claude-code", basis: "user_agent", run: claudeB, runBasis: "client", class: "main", turn: 1, hasTask: true, tools: []string{"Agent"}, spawns: 1},
		"claude-code-main-task-notification":         {client: "claude-code", basis: "user_agent", run: claudeB, runBasis: "client", class: "main", turn: 1, hasTask: true},
		"claude-code-subagent-request":               {client: "claude-code", basis: "user_agent", run: claudeB + ".a08f93fe0336a5637", runBasis: "client", parent: claudeB, class: "subagent", turn: 1, turnStart: true, hasTask: true, agentType: "general-purpose"},
		"claude-code-compaction-request-manual":      {client: "claude-code", basis: "user_agent", run: claudeB, runBasis: "client", class: "compaction", turn: 1, hasTask: true},
		"claude-code-first-request-after-compaction": {client: "claude-code", basis: "user_agent", run: claudeB, runBasis: "client", class: "main", turn: 1, turnStart: true, compacted: true},
		"codex-first-request":                        {client: "codex", basis: "user_agent", run: codexA, runBasis: "client", class: "main", turn: 1, turnStart: true, hasTask: true},
		"codex-first-request-with-agents-md":         {client: "codex", basis: "user_agent", run: "01a210c8-7ad5-7e22-bb54-e4e049efa931", runBasis: "client", class: "main", turn: 1, turnStart: true, hasTask: true},
		"codex-tool-step":                            {client: "codex", basis: "user_agent", run: codexA, runBasis: "client", class: "main", turn: 1, hasTask: true, tools: []string{"exec_command"}},
		"codex-resume-second-prompt":                 {client: "codex", basis: "user_agent", run: codexA, runBasis: "client", class: "main", turn: 2, turnStart: true, hasTask: true},
		"codex-main-after-spawn-agent":               {client: "codex", basis: "user_agent", run: codexB, runBasis: "client", class: "main", turn: 1, hasTask: true, tools: []string{"spawn_agent"}, spawns: 1},
		"codex-subagent-request":                     {client: "codex", basis: "user_agent", run: codexB + ".01a210c8-8efb-7123-9410-18310de3bd57", runBasis: "client", parent: codexB, class: "subagent", turn: 1, turnStart: true, hasTask: true},
		"codex-compaction-request":                   {client: "codex", basis: "user_agent", run: codexC, runBasis: "client", class: "compaction", turn: 1, hasTask: true},
		"codex-first-request-after-compaction":       {client: "codex", basis: "user_agent", run: codexC, runBasis: "client", class: "main", turn: 1, compacted: true, hasTask: true},
		"gemini-cli-first-request":                   {client: "gemini-cli", basis: "user_agent", run: "derived", runBasis: "derived", class: "main", turn: 1, turnStart: true, hasTask: true},
		"gemini-cli-tool-step":                       {client: "gemini-cli", basis: "user_agent", run: "derived", runBasis: "derived", class: "main", turn: 1, hasTask: true, tools: []string{"run_shell_command"}},
		"gemini-cli-resume-second-prompt":            {client: "gemini-cli", basis: "user_agent", run: "derived", runBasis: "derived", class: "main", turn: 2, hasTask: true, tools: []string{"run_shell_command"}},
		"gemini-cli-main-after-invoke-agent":         {client: "gemini-cli", basis: "user_agent", run: "derived", runBasis: "derived", class: "main", turn: 1, hasTask: true, tools: []string{"invoke_agent"}, spawns: 1},
		"gemini-cli-subagent-request":                {client: "gemini-cli", basis: "user_agent", run: "derived", runBasis: "derived", class: "subagent", turn: 1, turnStart: true, hasTask: true},
		"gemini-cli-aux-complexity-router":           {client: "gemini-cli", basis: "user_agent", class: "auxiliary", turn: 1, hasTask: true},
		"opencode-anthropic-first-request":           {client: "opencode", basis: "user_agent", run: openA, runBasis: "client", class: "main", turn: 1, turnStart: true, hasTask: true},
		"opencode-anthropic-tool-step":               {client: "opencode", basis: "user_agent", run: openA, runBasis: "client", class: "main", turn: 1, hasTask: true, tools: []string{"bash"}},
		"opencode-anthropic-continue-second-prompt":  {client: "opencode", basis: "user_agent", run: openA, runBasis: "client", class: "main", turn: 2, turnStart: true, hasTask: true},
		"opencode-anthropic-main-after-task":         {client: "opencode", basis: "user_agent", run: openB, runBasis: "client", class: "main", turn: 1, hasTask: true, tools: []string{"task"}, spawns: 1},
		"opencode-anthropic-subagent-request":        {client: "opencode", basis: "user_agent", run: "ses_def341033ffeYx3i4klruCzNBr", runBasis: "client", parent: openB, class: "subagent", turn: 1, turnStart: true, hasTask: true},
		"opencode-anthropic-aux-title":               {client: "opencode", basis: "user_agent", run: openA, runBasis: "client", class: "auxiliary", turn: 1, hasTask: true},
		"opencode-chat-first-request":                {client: "opencode", basis: "user_agent", run: openC, runBasis: "client", class: "main", turn: 1, turnStart: true, hasTask: true},
		"opencode-chat-tool-step":                    {client: "opencode", basis: "user_agent", run: openC, runBasis: "client", class: "main", turn: 1, hasTask: true, tools: []string{"bash"}},
		"opencode-chat-aux-title":                    {client: "opencode", basis: "user_agent", run: openC, runBasis: "client", class: "auxiliary", turn: 2, hasTask: true},
		"pi-anthropic-first-request":                 {client: "pi", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, turnStart: true, hasTask: true},
		"pi-anthropic-tool-step":                     {client: "pi", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, hasTask: true, tools: []string{"bash"}},
		"pi-anthropic-continue-second-prompt":        {client: "pi", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 2, hasTask: true, tools: []string{"bash"}},
		"pi-chat-first-request":                      {client: "pi", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, turnStart: true, hasTask: true},
		"pi-chat-tool-step":                          {client: "pi", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, hasTask: true, tools: []string{"bash"}},
		"pi-responses-first-request":                 {client: "pi", basis: "system_prompt", run: piA, runBasis: "client", class: "main", turn: 1, turnStart: true, hasTask: true},
		"pi-responses-tool-step":                     {client: "pi", basis: "system_prompt", run: piA, runBasis: "client", class: "main", turn: 1, hasTask: true, tools: []string{"bash"}},
		"grok-cli-messages-first-request":            {client: "grok-cli", basis: "user_agent", run: "01a21d3f-82b3-7cf0-a2fd-9eab07ad9cc4", runBasis: "client", class: "main", turn: 1, turnStart: true, hasTask: true},
		"grok-cli-messages-tool-step":                {client: "grok-cli", basis: "user_agent", run: "01a21d3f-82b3-7cf0-a2fd-9eab07ad9cc4", runBasis: "client", class: "main", turn: 1, hasTask: true, tools: []string{"run_terminal_command"}},
		"grok-cli-messages-aux-title":                {client: "grok-cli", basis: "user_agent", class: "auxiliary", turn: 1, hasTask: true},
		"grok-cli-messages-aux-turn-summary":         {client: "grok-cli", basis: "user_agent", run: "01a21d3f-82b3-7cf0-a2fd-9eab07ad9cc4", runBasis: "client", class: "auxiliary", turn: 1, hasTask: true},
		"grok-cli-responses-first-request":           {client: "grok-cli", basis: "user_agent", run: "01a21d3f-9ed0-73c0-9815-1dd00b5309c6", runBasis: "client", class: "main", turn: 1, turnStart: true, hasTask: true},
		"grok-cli-responses-tool-step":               {client: "grok-cli", basis: "user_agent", run: "01a21d3f-9ed0-73c0-9815-1dd00b5309c6", runBasis: "client", class: "main", turn: 1, hasTask: true, tools: []string{"write"}},
		"grok-cli-chat-first-request":                {client: "grok-cli", basis: "user_agent", run: "01a21d40-2719-7f21-9d56-a87bf55411a6", runBasis: "client", class: "main", turn: 1, turnStart: true, hasTask: true},
		"grok-cli-chat-tool-step":                    {client: "grok-cli", basis: "user_agent", run: "01a21d40-2719-7f21-9d56-a87bf55411a6", runBasis: "client", class: "main", turn: 1, hasTask: true, tools: []string{"write"}},
		"openclaw-chat-first-request":                {client: "openclaw", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, turnStart: true, hasTask: true},
		"openclaw-chat-tool-step":                    {client: "openclaw", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, hasTask: true, tools: []string{"read"}},
		"hermes-agent-chat-first-request":            {client: "hermes-agent", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, turnStart: true, hasTask: true},
		"hermes-agent-chat-tool-step":                {client: "hermes-agent", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, hasTask: true, tools: []string{"read_file"}},
		"nod-chat-first-request":                     {client: "nod", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, turnStart: true, hasTask: true},
		"nod-chat-tool-step":                         {client: "nod", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, hasTask: true, tools: []string{"bash"}},
		"openclaw-chat-two-turns-first-request":      {client: "openclaw", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, turnStart: true, hasTask: true},
		"openclaw-chat-two-turns-second-prompt":      {client: "openclaw", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 2, turnStart: true, hasTask: true},
		"hermes-agent-chat-two-turns-first-request":  {client: "hermes-agent", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, turnStart: true, hasTask: true},
		"hermes-agent-chat-two-turns-second-prompt":  {client: "hermes-agent", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 2, turnStart: true, hasTask: true},
		"nod-chat-two-turns-first-request":           {client: "nod", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 1, turnStart: true, hasTask: true},
		"nod-chat-two-turns-second-prompt":           {client: "nod", basis: "system_prompt", run: "derived", runBasis: "derived", class: "main", turn: 2, turnStart: true, hasTask: true},
	}
	files, _ := filepath.Glob(filepath.Join("testdata", "agent_clients", "*.json"))
	if len(files) != len(cases) {
		t.Fatalf("%d fixtures, %d expectations: every captured request states what it is recognized as", len(files), len(cases))
	}
	for name, w := range cases {
		run := recognizeFixture(t, name, nil)
		if run == nil {
			t.Errorf("%s: not recognized", name)
			continue
		}
		// Against a run that counted nothing yet, every candidate is new.
		var tools []string
		fresh, _, _ := freshAgentTools(run.candidates, nil, 32)
		for _, tool := range fresh {
			tools = append(tools, tool.name)
			if tool.callID == "" {
				t.Errorf("%s: tool %s has no call ID", name, tool.name)
			}
		}
		runID := run.runID
		if strings.HasPrefix(runID, "derived-") && len(runID) == len("derived-")+32 {
			runID = "derived"
		}
		got := want{client: run.client, basis: run.clientBasis, run: runID, runBasis: run.runBasis, parent: run.parentRunID, class: run.class, turn: run.turn, turnStart: run.turnStart, compacted: run.compacted,
			hasTask: run.taskHash != "", tools: tools, spawns: len(run.spawnHashes), agentType: run.agentType}
		if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", w) {
			t.Errorf("%s:\n got  %+v\n want %+v", name, got, w)
		}
		if run.taskText != "" {
			t.Errorf("%s: task text kept with task_capture off", name)
		}
		if run.parentRunID != "" && run.parentBasis != "client" {
			t.Errorf("%s: parent basis %q", name, run.parentBasis)
		}
	}
}

// The calls of one run share its ID and its context window, whoever names
// the run: the client or the gateway.
func TestRecognizeAgentRunJoinsTheCallsOfARun(t *testing.T) {
	for _, group := range [][]string{
		{"gemini-cli-first-request", "gemini-cli-tool-step", "gemini-cli-resume-second-prompt"},
		{"pi-anthropic-first-request", "pi-anthropic-tool-step", "pi-anthropic-continue-second-prompt"},
		{"pi-chat-first-request", "pi-chat-tool-step"},
		{"openclaw-chat-first-request", "openclaw-chat-tool-step"},
		{"hermes-agent-chat-first-request", "hermes-agent-chat-tool-step"},
		{"nod-chat-first-request", "nod-chat-tool-step"},
		// The second message of one conversation joins the run of the first.
		{"openclaw-chat-two-turns-first-request", "openclaw-chat-two-turns-second-prompt"},
		{"hermes-agent-chat-two-turns-first-request", "hermes-agent-chat-two-turns-second-prompt"},
		{"nod-chat-two-turns-first-request", "nod-chat-two-turns-second-prompt"},
		{"claude-code-first-request-hint-headers", "claude-code-tool-step", "claude-code-continue-second-prompt"},
		{"codex-first-request", "codex-tool-step", "codex-resume-second-prompt"},
	} {
		first := recognizeFixture(t, group[0], nil)
		for _, name := range group[1:] {
			next := recognizeFixture(t, name, nil)
			if next.runID != first.runID || next.windowID != first.windowID || next.taskHash != first.taskHash {
				t.Errorf("%s and %s: run %s/%s, window %s/%s, task %s/%s", group[0], name, first.runID, next.runID, first.windowID, next.windowID, first.taskHash, next.taskHash)
			}
		}
	}
	// A subagent and the main agent of a client that names no run are two runs.
	if a, b := recognizeFixture(t, "gemini-cli-main-after-invoke-agent", nil), recognizeFixture(t, "gemini-cli-subagent-request", nil); a.runID == b.runID {
		t.Error("the subagent's derived run is the main agent's")
	}
	// After a compaction the run is the same and the window another.
	for _, pair := range [][2]string{{"claude-code-main-after-agent-spawn", "claude-code-first-request-after-compaction"}, {"codex-compaction-request", "codex-first-request-after-compaction"}} {
		before, after := recognizeFixture(t, pair[0], nil), recognizeFixture(t, pair[1], nil)
		if before.runID != after.runID || before.windowID == after.windowID || !after.compacted || before.compacted {
			t.Errorf("%s then %s: run %s/%s window %s/%s compacted %v/%v", pair[0], pair[1], before.runID, after.runID, before.windowID, after.windowID, before.compacted, after.compacted)
		}
	}
}

// The task a spawn tool hands a subagent hashes to the task the subagent's
// own first request begins with: what links a subagent whose client names
// no parent.
func TestRecognizeAgentRunSpawnTaskMatchesTheSubagentsTask(t *testing.T) {
	for _, pair := range [][2]string{
		{"gemini-cli-main-after-invoke-agent", "gemini-cli-subagent-request"},
		{"claude-code-main-after-agent-spawn", "claude-code-subagent-request"},
		{"codex-main-after-spawn-agent", "codex-subagent-request"},
		{"opencode-anthropic-main-after-task", "opencode-anthropic-subagent-request"},
	} {
		parent, child := recognizeFixture(t, pair[0], nil), recognizeFixture(t, pair[1], nil)
		if len(parent.spawnHashes) != 1 || child.taskHash == "" || parent.spawnHashes[0] != child.taskHash {
			t.Errorf("%s spawned %v, %s began with %s", pair[0], parent.spawnHashes, pair[1], child.taskHash)
		}
	}
}

// A derived run ID and a task hash are keyed and bound to the caller: the
// same bytes under another organization, team or key name another run, and
// neither says anything of the text.
func TestRecognizeAgentRunDigestsAreBoundToTheCaller(t *testing.T) {
	h, dialect, body := loadAgentFixture(t, "gemini-cli-first-request")
	cfg := &config.AgentRecognitionConfig{}
	base := recognizeAgentRun(cfg, testAgentKey, testAgentScope, h, dialect, body, "")
	again := recognizeAgentRun(cfg, testAgentKey, testAgentScope, h, dialect, body, "")
	if base.runID != again.runID || base.taskHash != again.taskHash {
		t.Fatal("the same request gave two digests")
	}
	for name, scope := range map[string]agentScope{
		"organization": {organization: "org-b", team: "team-a", keyID: "key-a"},
		"team":         {organization: "org-a", team: "team-b", keyID: "key-a"},
	} {
		other := recognizeAgentRun(cfg, testAgentKey, scope, h, dialect, body, "")
		if other.runID == base.runID || other.taskHash == base.taskHash || other.windowID == base.windowID {
			t.Errorf("another %s derived the same run, task hash or window", name)
		}
	}
	otherKey := recognizeAgentRun(cfg, testAgentKey, agentScope{organization: "org-a", team: "team-a", keyID: "key-b"}, h, dialect, body, "")
	if otherKey.runID == base.runID {
		t.Error("another key of the team derived the same run")
	}
	if otherKey.taskHash != base.taskHash {
		t.Error("a task hashes alike for the keys of one team, so a subagent on another key still links")
	}
	secret := recognizeAgentRun(cfg, []byte("another-secret-another-secret-00"), testAgentScope, h, dialect, body, "")
	if secret.runID == base.runID || secret.taskHash == base.taskHash {
		t.Error("the digest does not depend on its key")
	}
	if strings.Contains(base.runID+base.taskHash+base.windowID, "flaky") {
		t.Error("a digest carries text")
	}
}

func TestRecognizeAgentRunSettings(t *testing.T) {
	h, dialect, body := loadAgentFixture(t, "claude-code-first-request-default-headers")
	// The gateway's own session header wins over the client's run ID, and
	// then nothing is split or linked from the client's headers.
	sub, subDialect, subBody := loadAgentFixture(t, "claude-code-subagent-request")
	if run := recognizeAgentRun(&config.AgentRecognitionConfig{}, testAgentKey, testAgentScope, sub, subDialect, subBody, "my-session"); run.runID != "my-session" || run.runBasis != "declared" || run.parentRunID != "" || run.class != "subagent" {
		t.Errorf("declared session: %+v", run)
	}
	// Without the header, the run ID comes from the body field.
	noHeader := h.Clone()
	noHeader.Del("X-Claude-Code-Session-Id")
	if run := recognizeAgentRun(&config.AgentRecognitionConfig{}, testAgentKey, testAgentScope, noHeader, dialect, body, ""); run.runID != "7cb36c8c-bc5e-4dc0-aef8-5af419fa205e" || run.runBasis != "client" {
		t.Errorf("body field: %+v", run)
	}
	// A subagent the client does not name is told apart by its system
	// prompt and gets a run of its own under the session.
	unnamed := sub.Clone()
	for _, name := range []string{"x-claude-code-agent-id", "x-claude-code-agent-type", "x-claude-code-request-class", "x-claude-1p-request-class"} {
		unnamed.Del(name)
	}
	if run := recognizeAgentRun(&config.AgentRecognitionConfig{}, testAgentKey, testAgentScope, unnamed, subDialect, subBody, ""); run.class != "subagent" || run.parentRunID != "5d07fafa-aab3-41f4-acf6-e15afe349e63" || !strings.HasPrefix(run.runID, run.parentRunID+".w") {
		t.Errorf("unnamed subagent: %+v", run)
	}
	// task_capture keeps the first characters of the typed text only.
	for mode, chars := range map[string]int{"off": 0, "preview": 200, "full": 2000} {
		long := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"` + strings.Repeat("é", 3000) + `"}]`)}
		run := recognizeAgentRun(&config.AgentRecognitionConfig{TaskCapture: mode}, testAgentKey, testAgentScope, h, "messages", long, "")
		if got := len([]rune(run.taskText)); got != chars {
			t.Errorf("task_capture %s kept %d characters, want %d", mode, got, chars)
		}
	}
	// derive_run false: a client without a run ID is named and joins no run.
	off := false
	gh, gd, gb := loadAgentFixture(t, "gemini-cli-first-request")
	if run := recognizeAgentRun(&config.AgentRecognitionConfig{DeriveRun: &off}, testAgentKey, testAgentScope, gh, gd, gb, ""); run == nil || run.client != "gemini-cli" || run.runID != "" {
		t.Errorf("derive_run false: %+v", run)
	}
	// builtin_clients false leaves only the operator's rules.
	if run := recognizeAgentRun(&config.AgentRecognitionConfig{BuiltinClients: &off}, testAgentKey, testAgentScope, h, dialect, body, ""); run != nil {
		t.Errorf("builtin_clients false still recognized %+v", run)
	}
	custom := &config.AgentRecognitionConfig{BuiltinClients: &off, Clients: []config.AgentClientRule{{Name: "house-agent", UserAgentPrefixes: []string{"claude-cli/"}, RunHeaders: []string{"X-Claude-Code-Session-Id"}}}}
	if run := recognizeAgentRun(custom, testAgentKey, testAgentScope, h, dialect, body, ""); run == nil || run.client != "house-agent" || run.runBasis != "client" {
		t.Errorf("operator rule: %+v", run)
	}
	// An unknown client is not recognized unless unknown_client asks for
	// its product name, and then it is a name only.
	plain := http.Header{"User-Agent": []string{"OpenAI/Python 2.20.0"}}
	chat := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"hello"}]`)}
	if run := recognizeAgentRun(&config.AgentRecognitionConfig{}, testAgentKey, testAgentScope, plain, "chat", chat, ""); run != nil {
		t.Errorf("an SDK call was recognized: %+v", run)
	}
	if run := recognizeAgentRun(&config.AgentRecognitionConfig{UnknownClient: "user_agent_product"}, testAgentKey, testAgentScope, plain, "chat", chat, ""); run == nil || run.client != "openai" || run.runID != "" || run.taskHash != "" {
		t.Errorf("unknown_client user_agent_product: %+v", run)
	}
	// max_tool_steps bounds what one request adds; the rest is counted.
	var blocks, results []string
	for i := 0; i < 5; i++ {
		blocks = append(blocks, fmt.Sprintf(`{"type":"tool_use","id":"toolu_%d","name":"Read","input":{}}`, i))
		results = append(results, fmt.Sprintf(`{"type":"tool_result","tool_use_id":"toolu_%d","content":"x","is_error":%v}`, i, i == 0))
	}
	many := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"go"},{"role":"assistant","content":[` + strings.Join(blocks, ",") + `]},{"role":"user","content":[` + strings.Join(results, ",") + `]}]`)}
	limited := &config.AgentRecognitionConfig{MaxToolSteps: 3}
	run := recognizeAgentRun(limited, testAgentKey, testAgentScope, h, "messages", many, "")
	tools, dropped, ids := freshAgentTools(run.candidates, nil, limited.ToolStepLimit())
	if len(run.candidates) != 5 || len(tools) != 3 || dropped != 2 || !tools[0].failed || tools[1].failed || len(ids) != 5 {
		t.Errorf("max_tool_steps: %+v dropped %d, counted %v", tools, dropped, ids)
	}
	// A tool name or call ID that is not a short identifier is not kept.
	odd := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"go"},{"role":"assistant","content":[{"type":"tool_use","id":"id with spaces","name":"rm -rf / && echo secret","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"id with spaces","content":"x"}]}]`)}
	if run := recognizeAgentRun(&config.AgentRecognitionConfig{}, testAgentKey, testAgentScope, h, "messages", odd, ""); len(run.candidates) != 1 || run.candidates[0].name != "" || run.candidates[0].callID != "" || !run.candidates[0].tail {
		t.Errorf("unsafe tool name kept: %+v", run.candidates)
	}
}

func TestAgentBodyField(t *testing.T) {
	body := map[string]json.RawMessage{
		"prompt_cache_key": json.RawMessage(`"abc"`),
		"metadata":         json.RawMessage(`{"user_id":"{\"session_id\":\"s-1\",\"n\":2}","plain":"p"}`),
		"number":           json.RawMessage(`7`),
		"control":          json.RawMessage(`"a\nb"`),
	}
	for path, want := range map[string]string{"prompt_cache_key": "abc", "metadata.plain": "p", "metadata.user_id>session_id": "s-1", "metadata.user_id>missing": "", "metadata.missing": "", "number": "", "control": "",
		"prompt_cache_key>x": "", "metadata.plain>x": "", "metadata.user_id>n": ""} {
		if got := agentBodyField(body, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

// The shipped rules are valid as operator rules would have to be, and read
// no credential header.
func TestBuiltinAgentClientsAreValidRules(t *testing.T) {
	rules := config.BuiltinAgentClients()
	if len(rules) == 0 {
		t.Fatal("no shipped rule")
	}
	c := config.Config{AgentRecognition: config.AgentRecognitionConfig{Clients: rules}}
	if err := c.ValidateAgentRecognition(); err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		if r.Source == "" {
			t.Errorf("rule %s cites no source", r.Name)
		}
	}
}

// agy, through the Code Assist route: the gateway reads the envelope's
// "request" member, a Gemini request. The User-Agent is the one agy 1.5.27
// sent in the owner's real run (2026-12-08); the session field is the one
// agy's embedded request descriptor declares (session_id, sessionId in
// JSON). The body below is made up: the run captured header and member
// names, not a body.
func TestRecognizeAntigravity(t *testing.T) {
	h := http.Header{}
	h.Set("User-Agent", "antigravity/cli/1.5.27 (aidev_client; os_type=darwin; arch=arm64; cl=1039158183; auth_method=consumer)")
	body := func(session string) map[string]json.RawMessage {
		inner := `{"contents":[{"role":"user","parts":[{"text":"Say hello in five words"}]}],"systemInstruction":{"parts":[{"text":"made-up system"}]}` + session + `}`
		var out map[string]json.RawMessage
		if err := json.Unmarshal([]byte(inner), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	cfg := &config.AgentRecognitionConfig{}
	for name, tc := range map[string]struct{ session, run, basis string }{
		"protobuf JSON name": {`,"sessionId":"made-up-session-0001"`, "made-up-session-0001", "client"},
		"proto field name":   {`,"session_id":"made-up-session-0002"`, "made-up-session-0002", "client"},
		"no session":         {"", "derived", "derived"},
	} {
		run := recognizeAgentRun(cfg, testAgentKey, testAgentScope, h, "generate_content", body(tc.session), "")
		if run == nil {
			t.Fatalf("%s: agy's request is not recognized", name)
		}
		runID := run.runID
		if strings.HasPrefix(runID, "derived-") {
			runID = "derived"
		}
		if run.client != "antigravity" || run.clientBasis != "user_agent" || runID != tc.run || run.runBasis != tc.basis || run.turn != 1 || run.taskHash == "" {
			t.Errorf("%s: %+v", name, run)
		}
	}
	// Another client's name is not taken for agy.
	h.Set("User-Agent", "GeminiCLI/0.71.1/gemini-3.1-pro-preview (linux; arm64; terminal)")
	if run := recognizeAgentRun(cfg, testAgentKey, testAgentScope, h, "generate_content", body(""), ""); run == nil || run.client != "gemini-cli" {
		t.Fatalf("Gemini CLI: %+v", run)
	}
}

// A sealed task opens only as the task of its own run, team and
// organization, under the key that wrapped it.
func TestAgentTaskSealIsBoundToItsRun(t *testing.T) {
	k1 := config.ContentKey{Ref: "aaaaaaaaaaaaaaaa", Key: []byte(strings.Repeat("k", 32))}
	k2 := config.ContentKey{Ref: "bbbbbbbbbbbbbbbb", Key: []byte(strings.Repeat("n", 32))}
	task, err := sealAgentTask(k1, "team-a", "org-a", "run-1", "Fix the flaky login test", time.Now().Add(time.Hour))
	if err != nil || task.Chars != 24 || task.KeyRef != k1.Ref || strings.Contains(string(task.Ciphertext), "flaky") {
		t.Fatal("seal", err, task)
	}
	run := store.AgentRun{TeamID: "team-a", OrganizationID: "org-a", RunID: "run-1", TaskKeyRef: task.KeyRef, TaskWrappedKey: task.WrappedKey, TaskCiphertext: task.Ciphertext}
	if text, err := openAgentTask([]config.ContentKey{k2, k1}, run); err != nil || text != "Fix the flaky login test" {
		t.Fatal("open", text, err)
	}
	for name, other := range map[string]store.AgentRun{
		"another run":          {TeamID: "team-a", OrganizationID: "org-a", RunID: "run-2"},
		"another team":         {TeamID: "team-b", OrganizationID: "org-a", RunID: "run-1"},
		"another organization": {TeamID: "team-a", OrganizationID: "org-b", RunID: "run-1"},
	} {
		other.TaskKeyRef, other.TaskWrappedKey, other.TaskCiphertext = task.KeyRef, task.WrappedKey, task.Ciphertext
		if _, err := openAgentTask([]config.ContentKey{k1}, other); err == nil {
			t.Errorf("the task opened as the task of %s", name)
		}
	}
	if _, err := openAgentTask([]config.ContentKey{k2}, run); err == nil {
		t.Error("the task opened without its key")
	}
	// A rotation wraps the same data key under the current content key.
	transform := AgentTaskRewrapTransform([]config.ContentKey{k2, k1})
	next, err := transform(run)
	if err != nil {
		t.Fatal(err)
	}
	run.TaskKeyRef, run.TaskWrappedKey = k2.Ref, next
	if text, err := openAgentTask([]config.ContentKey{k2}, run); err != nil || text != "Fix the flaky login test" {
		t.Fatal("after the rewrap", text, err)
	}
	if _, err := transform(run); err == nil {
		t.Error("a task already under the current key was rewrapped")
	}
	if _, err := AgentTaskRewrapTransform([]config.ContentKey{k2})(store.AgentRun{TaskKeyRef: "cccccccccccccccc"}); !errors.Is(err, store.ErrContentRewrapUnknownKey) {
		t.Error("an unknown key:", err)
	}
}

// A compacted context is one window however far it grows: the summary that
// began it names it, so one compaction is counted and drawn once.
func TestRecognizeAgentRunCompactedWindowIsStable(t *testing.T) {
	h, _, _ := loadAgentFixture(t, "claude-code-first-request-default-headers")
	summary := `{"role":"user","content":"This session is being continued from a previous conversation that ran out of context. Summary: fixing the login test."}`
	steps := []string{
		summary,
		summary + `,{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"},{"type":"text","text":"<system-reminder>\nnote\n</system-reminder>"}]}`,
		summary + `,{"role":"assistant","content":"done"},{"role":"user","content":"Now add a regression test"}`,
	}
	var windows []string
	for _, messages := range steps {
		run := recognizeAgentRun(&config.AgentRecognitionConfig{}, testAgentKey, testAgentScope, h, "messages", map[string]json.RawMessage{"messages": json.RawMessage("[" + messages + "]")}, "")
		if run == nil || !run.compacted || run.taskHash != "" {
			t.Fatalf("compacted window: %+v", run)
		}
		windows = append(windows, run.windowID)
	}
	if windows[0] == "" || windows[1] != windows[0] || windows[2] != windows[0] {
		t.Fatal("one compacted window got several IDs:", windows)
	}
	// Before anything is typed, messages the client adds do not move the window either.
	first := `{"role":"user","content":"<system-reminder>\ncontext\n</system-reminder>"}`
	a := recognizeAgentRun(&config.AgentRecognitionConfig{}, testAgentKey, testAgentScope, h, "messages", map[string]json.RawMessage{"messages": json.RawMessage("[" + first + "]")}, "")
	b := recognizeAgentRun(&config.AgentRecognitionConfig{}, testAgentKey, testAgentScope, h, "messages", map[string]json.RawMessage{"messages": json.RawMessage("[" + first + `,{"role":"assistant","content":"hm"},{"role":"user","content":"<system-reminder>\nmore\n</system-reminder>"}]`)}, "")
	if a.windowID == "" || a.windowID != b.windowID {
		t.Fatal("an untyped window moved:", a.windowID, b.windowID)
	}
}

// Digest parts are length-prefixed, and an agent ID cannot name another
// run's child.
func TestAgentDigestAndChildRunAreUnambiguous(t *testing.T) {
	if agentDigest(testAgentKey, "x", "a\x00b", "c") == agentDigest(testAgentKey, "x", "a", "b\x00c") {
		t.Error("two part lists gave one digest")
	}
	h, dialect, body := loadAgentFixture(t, "claude-code-subagent-request")
	h.Set("x-claude-code-agent-id", "a.b")
	run := recognizeAgentRun(&config.AgentRecognitionConfig{}, testAgentKey, testAgentScope, h, dialect, body, "")
	if strings.HasSuffix(run.runID, ".a.b") {
		t.Error("an agent ID with the separator named a child run:", run.runID)
	}
}

// The tool results a request may be the first to report are those of the
// conversation's trailing block: back from the end over tool results and
// over model messages made only of tool calls, up to a model message with
// text or to what the user typed.
func TestRecognizeAgentRunToolCandidates(t *testing.T) {
	h, _, _ := loadAgentFixture(t, "claude-code-first-request-default-headers")
	cfg := &config.AgentRecognitionConfig{}
	candidates := func(dialect, field, items string) string {
		t.Helper()
		run := recognizeAgentRun(cfg, testAgentKey, testAgentScope, h, dialect, map[string]json.RawMessage{field: json.RawMessage("[" + items + "]")}, "")
		if run == nil {
			t.Fatal("not recognized")
		}
		var out []string
		for _, c := range run.candidates {
			label := c.name + ":" + c.callID
			if c.tail {
				label += "*"
			}
			out = append(out, label)
		}
		return strings.Join(out, " ")
	}
	call := func(id, name string) string {
		return `{"type":"function_call","call_id":"` + id + `","name":"` + name + `","arguments":"{}"}`
	}
	output := func(id string) string { return `{"type":"function_call_output","call_id":"` + id + `","output":"ok"}` }
	typed := `{"role":"user","content":[{"type":"input_text","text":"Fix the flaky login test"}]}`
	// Two tools of one model answer, each call written next to its result:
	// both are candidates, and only the last follows the last model item.
	if got := candidates("responses", "input", strings.Join([]string{typed, call("c1", "read"), output("c1"), call("c2", "bash"), output("c2")}, ",")); got != "read:c1 bash:c2*" {
		t.Error("call/output pairs:", got)
	}
	// The same calls written together, as other clients write them.
	if got := candidates("responses", "input", strings.Join([]string{typed, call("c1", "read"), call("c2", "bash"), output("c1"), output("c2")}, ",")); got != "read:c1* bash:c2*" {
		t.Error("calls then outputs:", got)
	}
	// A model message with text ends the block: what came before it was
	// reported by the call that message answered.
	said := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Now the test."}]}`
	if got := candidates("responses", "input", strings.Join([]string{typed, call("c1", "read"), output("c1"), said, call("c2", "bash"), output("c2")}, ",")); got != "bash:c2*" {
		t.Error("after a model message with text:", got)
	}
	// Messages: the model said something with its call, so the block is
	// that one step.
	use := func(id, name, text string) string {
		blocks := `{"type":"tool_use","id":"` + id + `","name":"` + name + `","input":{}}`
		if text != "" {
			blocks = `{"type":"text","text":"` + text + `"},` + blocks
		}
		return `{"role":"assistant","content":[` + blocks + `]}`
	}
	result := func(id string) string {
		return `{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"ok"},{"type":"text","text":"<system-reminder>\nnote\n</system-reminder>"}]}`
	}
	first := `{"role":"user","content":"Fix the flaky login test"}`
	if got := candidates("messages", "messages", strings.Join([]string{first, use("t0", "Grep", ""), result("t0"), use("t1", "Read", "Let me read it."), result("t1")}, ",")); got != "Read:t1*" {
		t.Error("a model message with text and a call:", got)
	}
	// A model that calls tools without a word: the chain goes back to what
	// the user typed, and no further.
	second := `{"role":"user","content":"Now add a regression test"}`
	chain := []string{first, use("old", "Bash", ""), result("old"), `{"role":"assistant","content":"Done."}`, second}
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("t%d", i)
		chain = append(chain, use(id, "Edit", ""), result(id))
	}
	if got := candidates("messages", "messages", strings.Join(chain, ",")); got != "Edit:t0 Edit:t1 Edit:t2 Edit:t3*" {
		t.Error("a chain of calls without text:", got)
	}
	// What the user just typed reports nothing.
	if got := candidates("messages", "messages", strings.Join(chain[:5], ",")); got != "" {
		t.Error("a new prompt:", got)
	}
	// The block is bounded: the latest are kept.
	long := []string{first}
	for i := 0; i < agentMaxToolCandidates+10; i++ {
		id := fmt.Sprintf("t%d", i)
		long = append(long, use(id, "Edit", ""), result(id))
	}
	run := recognizeAgentRun(cfg, testAgentKey, testAgentScope, h, "messages", map[string]json.RawMessage{"messages": json.RawMessage("[" + strings.Join(long, ",") + "]")}, "")
	if n := len(run.candidates); n != agentMaxToolCandidates || run.candidates[0].callID != "t10" || run.candidates[n-1].callID != fmt.Sprintf("t%d", agentMaxToolCandidates+9) {
		t.Errorf("bound: %d candidates, from %s", n, run.candidates[0].callID)
	}
}

// A run counts a tool step once: a candidate whose call ID it holds is not
// new, a result with no usable call ID counts only after the model's last
// message, and max_tool_steps bounds the new ones.
func TestFreshAgentTools(t *testing.T) {
	candidates := []agentToolStep{{name: "read", callID: "c1"}, {name: "bash", callID: "c2"}, {name: "odd"}, {name: "bash", callID: "c2", tail: true}, {name: "edit", callID: "c3", tail: true}, {name: "odd", tail: true}}
	names := func(tools []agentToolStep) string {
		var out []string
		for _, tool := range tools {
			out = append(out, tool.name+":"+tool.callID)
		}
		return strings.Join(out, " ")
	}
	tools, dropped, ids := freshAgentTools(candidates, nil, 32)
	if names(tools) != "read:c1 bash:c2 edit:c3 odd:" || dropped != 0 || strings.Join(ids, ",") != "c1,c2,c3" {
		t.Error("a run that counted nothing:", names(tools), dropped, ids)
	}
	tools, dropped, ids = freshAgentTools(candidates, []string{"c0", "c1", "c2"}, 32)
	if names(tools) != "edit:c3 odd:" || dropped != 0 || strings.Join(ids, ",") != "c3" {
		t.Error("a run that counted the first two:", names(tools), dropped, ids)
	}
	// Past the limit a step is dropped, and its call ID still counted, so
	// the next request does not offer it as new.
	tools, dropped, ids = freshAgentTools(candidates, nil, 2)
	if names(tools) != "read:c1 bash:c2" || dropped != 2 || strings.Join(ids, ",") != "c1,c2,c3" {
		t.Error("max_tool_steps:", names(tools), dropped, ids)
	}
	if tools, dropped, ids := freshAgentTools(candidates[:2], []string{"c1", "c2"}, 32); len(tools)+dropped+len(ids) != 0 {
		t.Error("a request sent again added", tools, dropped, ids)
	}
}

// The request that begins a run is recognisable: one typed message, last,
// and nothing from the model. It is what lets a second derived run that
// begins with the same bytes start a generation of its own.
func TestRecognizeAgentRunFreshStart(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("testdata", "agent_clients", "*.json"))
	fresh := 0
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".json")
		run := recognizeFixture(t, name, nil)
		if run == nil {
			t.Fatalf("%s: not recognized", name)
		}
		// A first request and a subagent's first request begin a run; a tool
		// step, a second prompt, a compaction, the window after one and a
		// helper call do not.
		want := (strings.Contains(name, "first-request") || strings.HasSuffix(name, "subagent-request")) && !strings.Contains(name, "after-compaction")
		if run.freshStart != want {
			t.Errorf("%s: fresh start %v, want %v", name, run.freshStart, want)
		}
		if run.freshStart {
			fresh++
		}
		if derived := run.runBasis == store.AgentRunBasisDerived; derived != (run.baseRunID != "") || derived && run.baseRunID != run.runID {
			t.Errorf("%s: base run ID %q of run %q (%s)", name, run.baseRunID, run.runID, run.runBasis)
		}
	}
	if fresh < 10 {
		t.Fatal("few fixtures begin a run:", fresh)
	}
}

// A client's own context message after the typed one does not hide the
// start of a turn (OpenClaw, Nod); a compaction request that follows a user
// message directly is still the compaction, and a context message after a
// tool result starts nothing.
func TestRecognizeAgentRunTurnStartBehindContext(t *testing.T) {
	recognize := func(fixtureName string, edit func(body map[string]json.RawMessage)) *agentRun {
		t.Helper()
		h, dialect, body := loadAgentFixture(t, fixtureName)
		edit(body)
		return recognizeAgentRun(&config.AgentRecognitionConfig{}, testAgentKey, testAgentScope, h, dialect, body, "")
	}
	items := func(raw json.RawMessage) []json.RawMessage {
		var out []json.RawMessage
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	pack := func(list []json.RawMessage) json.RawMessage {
		raw, err := json.Marshal(list)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	// /compact right after a prompt the model never answered: the request
	// for a summary follows a user message with no tool step between.
	run := recognize("codex-compaction-request", func(body map[string]json.RawMessage) {
		var kept []json.RawMessage
		for _, item := range items(body["input"]) {
			var kind struct{ Type string }
			_ = json.Unmarshal(item, &kind)
			if kind.Type != "function_call" && kind.Type != "function_call_output" {
				kept = append(kept, item)
			}
		}
		body["input"] = pack(kept)
	})
	if run == nil || run.class != config.AgentClassCompaction || run.turnStart || run.freshStart {
		t.Fatalf("compaction after a user message: %+v", run)
	}
	// The context message after a tool result is not a typed turn.
	run = recognize("openclaw-chat-tool-step", func(body map[string]json.RawMessage) {
		body["messages"] = pack(append(items(body["messages"]), json.RawMessage(`{"role":"user","content":"OpenClaw runtime context:\nnone"}`)))
	})
	if run == nil || run.turnStart || run.freshStart {
		t.Fatalf("context after a tool result: %+v", run)
	}
	// A blank message after the typed one is not context: as before, the
	// request starts no turn.
	run = recognize("hermes-agent-chat-first-request", func(body map[string]json.RawMessage) {
		body["messages"] = pack(append(items(body["messages"]), json.RawMessage(`{"role":"user","content":"   "}`)))
	})
	if run == nil || run.turnStart {
		t.Fatalf("blank message after the typed one: %+v", run)
	}
}
