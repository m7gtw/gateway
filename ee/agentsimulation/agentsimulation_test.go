package agentsimulation

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSimulatedTurn(t *testing.T) {
	for name, tc := range map[string]struct{ in, msg, stop string }{
		"json":         {`{"message":"Where is my order?","stop":"continue"}`, "Where is my order?", simulationContinue},
		"fenced":       {"```json\n{\"message\":\"\",\"stop\":\"goal_reached\"}\n```", "", simulationGoalReached},
		"gave up":      {`Sure. {"message":"Forget it.","stop":"gave_up"}`, "Forget it.", simulationGaveUp},
		"off topic":    {`{"stop":"off_topic"}`, "", simulationOffTopic},
		"unknown stop": {`{"message":"Hi","stop":"maybe"}`, "Hi", simulationContinue},
		"plain text":   {"I still need the refund.", "I still need the refund.", simulationContinue},
	} {
		msg, stop := simulatedTurn(tc.in)
		if msg != tc.msg || stop != tc.stop {
			t.Fatalf("%s: got %q %q, want %q %q", name, msg, stop, tc.msg, tc.stop)
		}
	}
}

func TestParseScenario(t *testing.T) {
	if _, err := parseScenario(json.RawMessage(`"just text"`)); err == nil {
		t.Fatal("text is not a scenario")
	}
	if _, err := parseScenario(json.RawMessage(`{"persona":"no goal"}`)); err == nil {
		t.Fatal("a scenario needs a goal")
	}
	if _, err := parseScenario(json.RawMessage(`{"goal":"refund","max_turns":31}`)); err == nil {
		t.Fatal("max_turns above the limit")
	}
	if _, err := parseScenario(json.RawMessage(`{"goal":"` + strings.Repeat("x", simulationMaxText+1) + `"}`)); err == nil {
		t.Fatal("a text above the limit")
	}
	sc, err := parseScenario(json.RawMessage(`{"goal":" Get a refund ","persona":"An impatient customer","max_turns":4}`))
	if err != nil || sc.Goal != "Get a refund" || sc.MaxTurns != 4 {
		t.Fatalf("scenario %+v %v", sc, err)
	}
	if got := fillScenario(defaultSimulatorPrompt, sc); !strings.Contains(got, "Get a refund") || !strings.Contains(got, "An impatient customer") || !strings.Contains(got, "(not given)") || strings.Contains(got, "{{") {
		t.Fatalf("filled prompt %q", got)
	}
}
