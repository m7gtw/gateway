// Package agentsimulation is the Enterprise agent simulation of the evals
// (agent_simulation), under the m7gtw Enterprise License: scenarios
// as dataset items, the simulated user and the conversation it holds with
// the agent under test.
package agentsimulation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Agent simulation: an experiment whose dataset items are scenarios.
// For each scenario a simulated user, a chat alias of the team with a
// persona, a goal and guidelines, talks to the agent under test (the run's
// alias, with its prompt, or the team's endpoint) turn by turn. The conversation ends when the
// simulated user says the goal is reached, gives up or goes off topic, or at
// the turn limit; the run's evaluators then judge the whole transcript. Every
// call of both sides is an ordinary gateway request: routed, budgeted and
// priced, in one session (X-Gateway-Session-Id) of the request log.

const agentSimulationFlag = "agent_simulation"

// The response header of a call's valued cost and the request header of a
// session, as the gateway names them.
const (
	costHeader = "X-Gateway-Cost-USD"
)

type simulationConfig = eehooks.SimulationConfig

type module struct{ h eehooks.SimulationHost }

func init() {
	eehooks.Simulation = &eehooks.SimulationHooks{
		SessionAllowed: func(h eehooks.SimulationHost, r *http.Request, team string) bool {
			return (&module{h: h}).sessionAgentSimulation(r, team)
		},
		Check: checkSimulation,
		Ends:  simulationEnds,
		Converse: func(ctx, itemCtx context.Context, h eehooks.SimulationHost, run store.EvalRun, prompt *config.PromptDefinition, sim *eehooks.SimulationConfig, caller *config.Key, item store.EvalRunItem, requestID string, result *store.EvalRunItem) (json.RawMessage, bool) {
			return (&module{h: h}).simulateConversation(ctx, itemCtx, run, prompt, sim, caller, item, requestID, result)
		},
	}
}

const (
	simulationDefaultTurns = 8
	simulationMaxTurns     = 30
	// simulationMaxText bounds one simulated message and one goal, persona,
	// guidelines or success text of a scenario.
	simulationMaxText = 4000
)

// The ways a conversation ends, recorded on the item's output.
const (
	simulationGoalReached = "goal_reached"
	simulationGaveUp      = "gave_up"
	simulationOffTopic    = "off_topic"
	simulationTurnLimit   = "turn_limit"
	simulationContinue    = "continue"
)

const (
	simulationDefaultConcurrency = 2
	simulationMaxConcurrency     = 4
)

// simulationScenario is one dataset item of a simulation run.
type simulationScenario struct {
	Goal       string `json:"goal"`
	Persona    string `json:"persona"`
	Guidelines string `json:"guidelines"`
	Success    string `json:"success"`
	Opening    string `json:"opening"`
	MaxTurns   int    `json:"max_turns"`
}

// defaultSimulatorPrompt is the simulated user's instructions when the run
// sets none; {{goal}}, {{persona}}, {{guidelines}} and {{success}} are the
// scenario's.
const defaultSimulatorPrompt = `You play a user talking to an AI assistant, to test it. Stay in character for the whole conversation.

Who you are: {{persona}}
Your goal: {{goal}}
What you know and how you behave: {{guidelines}}
The goal is reached when: {{success}}

Rules:
- Write only the user's next message, as that person would write it: their tone, length and level of detail. Never write the assistant's part.
- Do not reveal that you are a simulation, and do not help the assistant more than this person would.
- Answer with JSON only: {"message": "<your next message>", "stop": "continue" | "goal_reached" | "gave_up" | "off_topic"}.
- "goal_reached" when the assistant has done what you needed; "gave_up" when this person would stop trying; "off_topic" when the assistant keeps answering something else. With a stop other than "continue", "message" may be empty.`

// parseScenario reads a scenario item: an object with at least a goal.
func parseScenario(input json.RawMessage) (simulationScenario, error) {
	var sc simulationScenario
	if err := json.Unmarshal(input, &sc); err != nil {
		return sc, fmt.Errorf("a simulation item is an object {goal, persona, guidelines, success, opening, max_turns}")
	}
	sc.Goal, sc.Persona = strings.TrimSpace(sc.Goal), strings.TrimSpace(sc.Persona)
	if sc.Goal == "" {
		return sc, fmt.Errorf("a simulation item needs a goal")
	}
	for _, t := range []string{sc.Goal, sc.Persona, sc.Guidelines, sc.Success, sc.Opening} {
		if len(t) > simulationMaxText {
			return sc, fmt.Errorf("a simulation item's texts are at most %d characters each", simulationMaxText)
		}
	}
	if sc.MaxTurns < 0 || sc.MaxTurns > simulationMaxTurns {
		return sc, fmt.Errorf("max_turns is 1-%d", simulationMaxTurns)
	}
	return sc, nil
}

// checkSimulation validates a run's simulation at creation: the simulated
// user is an enabled chat alias, the turn limit is in range and every item
// of the dataset is a scenario.
func checkSimulation(c *config.Config, in *simulationConfig, items []store.EvalDatasetItem) error {
	in.UserModel, in.UserPrompt = strings.TrimSpace(in.UserModel), strings.TrimSpace(in.UserPrompt)
	chat := false
	for _, m := range c.Models {
		chat = chat || (m.ID == in.UserModel && !m.Disabled && m.Supports("chat"))
	}
	if !chat {
		return fmt.Errorf("simulation.user_model must be an enabled chat alias")
	}
	if in.MaxTurns == 0 {
		in.MaxTurns = simulationDefaultTurns
	}
	if in.MaxTurns < 1 || in.MaxTurns > simulationMaxTurns {
		return fmt.Errorf("simulation.max_turns is 1-%d", simulationMaxTurns)
	}
	if len(in.UserPrompt) > 16000 {
		return fmt.Errorf("simulation.user_prompt is at most 16000 characters")
	}
	if in.Temperature != nil && (*in.Temperature < 0 || *in.Temperature > 2) {
		return fmt.Errorf("simulation.temperature is 0-2")
	}
	if in.MaxCostUSD < 0 || in.MaxCostUSD > 100000 {
		return fmt.Errorf("simulation.max_cost_usd is 0 (no ceiling) to 100000")
	}
	if in.Concurrency == 0 {
		in.Concurrency = simulationDefaultConcurrency
	}
	if in.Concurrency < 1 || in.Concurrency > simulationMaxConcurrency {
		return fmt.Errorf("simulation.concurrency is 1-%d", simulationMaxConcurrency)
	}
	for _, it := range items {
		if _, err := parseScenario(it.Input); err != nil {
			return fmt.Errorf("item %s: %w", it.ID, err)
		}
	}
	return nil
}

// sessionAgentSimulation answers whether the session may start a simulation
// for the team: the flag on, experiment traces available, and the team's
// plan including agent_simulation.
func (m *module) sessionAgentSimulation(r *http.Request, team string) bool {
	c := m.h.Config(r)
	if !c.Features[agentSimulationFlag] || !m.h.SessionExperimentTraces(r, team) {
		return false
	}
	return m.h.KeyTeamFeature(r, team, agentSimulationFlag)
}

// simulationSession is the session ID of one conversation: stable for the
// run's item, within the header's 64 characters.
func simulationSession(run store.EvalRun, item store.EvalRunItem) string {
	sum := sha256.Sum256([]byte(run.ID + "\x00" + item.ItemID))
	return "sim-" + hex.EncodeToString(sum[:12])
}

// overCeiling answers whether the run's cost has reached its simulation's
// spend ceiling: the larger of the ledger's valued cost (every call of the
// run, the judges included, once written) and this process's own count of
// the conversations' calls (written or not). A ledger that cannot be read
// stops the run too: a ceiling that cannot be checked is not enforced by
// guessing.
func (m *module) overCeiling(ctx context.Context, run store.EvalRun, sim *simulationConfig) bool {
	if sim.MaxCostUSD <= 0 {
		return false
	}
	local := m.h.SimulationSpent(ctx)
	if local >= sim.MaxCostUSD {
		return true
	}
	costs, _, err := m.h.Store().EvalLedgerCosts(ctx, []string{run.ID})
	if err != nil {
		m.h.Log().WarnContext(ctx, "simulation_ceiling_unreadable", "run", run.ID, "error", err)
		return true
	}
	spent, _ := strconv.ParseFloat(costs[run.ID].KnownUSD, 64)
	return max(spent, local) >= sim.MaxCostUSD
}

var simulationEndRE = lazyregexp.New(`\[end: (\w+) after \d+ turns\]$`)

// simulationEnds counts a run's conversations by how they ended (goal
// reached, gave up, off topic, turn limit), and the items that failed: the
// simulator check of a run.
func simulationEnds(items []store.EvalRunItem) map[string]int {
	ends := map[string]int{}
	for _, it := range items {
		switch it.Status {
		case "completed":
			if m := simulationEndRE.FindStringSubmatch(it.Output); m != nil {
				ends[m[1]]++
			}
		case "failed":
			ends["failed"]++
		}
	}
	return ends
}

func fillScenario(prompt string, sc simulationScenario) string {
	none := func(t string) string {
		if strings.TrimSpace(t) == "" {
			return "(not given)"
		}
		return t
	}
	return strings.NewReplacer("{{goal}}", sc.Goal, "{{persona}}", none(sc.Persona), "{{guidelines}}", none(sc.Guidelines), "{{success}}", none(sc.Success)).Replace(prompt)
}

// simulatedTurn reads the simulated user's answer: JSON {message, stop}, or
// plain text taken as the next message.
func simulatedTurn(content string) (string, string) {
	text := strings.TrimSpace(content)
	text = strings.TrimPrefix(strings.TrimPrefix(text, "```json"), "```")
	text = strings.TrimSpace(strings.TrimSuffix(text, "```"))
	var turn struct {
		Message string `json:"message"`
		Stop    string `json:"stop"`
	}
	if start, end := strings.Index(text, "{"), strings.LastIndex(text, "}"); start >= 0 && end > start {
		if json.Unmarshal([]byte(text[start:end+1]), &turn) == nil {
			switch turn.Stop {
			case simulationGoalReached, simulationGaveUp, simulationOffTopic:
				return strings.TrimSpace(turn.Message), turn.Stop
			}
			if strings.TrimSpace(turn.Message) != "" {
				return strings.TrimSpace(turn.Message), simulationContinue
			}
		}
	}
	return strings.TrimSpace(content), simulationContinue
}

// simulateConversation runs one scenario and fills the item's result: the
// transcript as its output, the agent's tokens and the conversation's
// duration. It answers the judges' input ({"messages": [...]} of the whole
// conversation) and whether the conversation could be held.
func (m *module) simulateConversation(ctx, itemCtx context.Context, run store.EvalRun, prompt *config.PromptDefinition, sim *simulationConfig, caller *config.Key, item store.EvalRunItem, requestID string, result *store.EvalRunItem) (json.RawMessage, bool) {
	sc, err := parseScenario(item.Input)
	if err != nil {
		result.Error = err.Error()
		return nil, false
	}
	maxTurns := sim.MaxTurns
	if sc.MaxTurns > 0 && sc.MaxTurns < maxTurns {
		maxTurns = sc.MaxTurns
	}
	if maxTurns <= 0 {
		maxTurns = simulationDefaultTurns
	}
	// The agent's own instructions: the system messages of the run's prompt,
	// rendered with the scenario's fields as its variables.
	system := []map[string]string{}
	if prompt != nil {
		if msgs, err := m.h.RunMessages(prompt, item.Input); err == nil {
			for _, m := range msgs {
				if m["role"] == "system" {
					system = append(system, m)
				}
			}
		}
	}
	userPrompt := sim.UserPrompt
	if userPrompt == "" {
		userPrompt = defaultSimulatorPrompt
	}
	userSystem := fillScenario(userPrompt, sc)
	session := simulationSession(run, item)
	// The item's request ID is the conversation's prefix: its calls are
	// <id>.a<turn> (the agent) and <id>.u<turn> (the simulated user), its
	// judges <id>.judge.…, and the run's cost counts them all.
	result.RequestID = requestID
	started := time.Now()
	history := []map[string]string{}
	end := simulationTurnLimit
	const ceilingErr = "the run reached its spend ceiling (simulation.max_cost_usd)"
	remote := m.h.SimulationRemote(ctx)
	// The item's trace and span are the agent's first answer; with an
	// endpoint as the agent (no gateway span of its own), the conversation's
	// first simulated-user call.
	agentTraced := false
	traceOf := func(traceparent string, agent bool) {
		tr, sp, _, _ := telemetry.ParseTraceparent(traceparent)
		if !run.Traced || sp == "" || agentTraced || !agent && result.TraceID != "" {
			return
		}
		result.TraceID, result.SpanID = tr, sp
		agentTraced = agent
	}
	nextUser := func(turn int) (string, string, bool) {
		// The simulated user sees the conversation from its side: the
		// agent's answers as the other party's messages.
		msgs := []map[string]string{{"role": "system", "content": userSystem}}
		for _, m := range history {
			role := "user"
			if m["role"] == "user" {
				role = "assistant"
			}
			msgs = append(msgs, map[string]string{"role": role, "content": m["content"]})
		}
		if len(history) == 0 {
			msgs = append(msgs, map[string]string{"role": "user", "content": "Start the conversation with your first message."})
		}
		if m.overCeiling(ctx, run, sim) {
			result.Error = ceilingErr
			return "", "", false
		}
		call := map[string]any{"model": sim.UserModel, "messages": msgs}
		if sim.Temperature != nil {
			call["temperature"] = *sim.Temperature
		}
		if sim.Seed != nil {
			call["seed"] = *sim.Seed
		}
		if run.CustomerOrg != "" {
			// Customer traffic is budgeted and needs an output bound,
			// the simulator's calls as the agent's.
			call["max_completion_tokens"] = m.h.EvalCustomerMaxOutputTokens()
		}
		body, _ := json.Marshal(call)
		code, header, answered := m.h.InternalCall(itemCtx, "POST", "/v1/chat/completions", body, caller, fmt.Sprintf("%s.u%d", requestID, turn), corekit.SessionHeader, session)
		traceOf(header.Get("Traceparent"), false)
		m.h.AddSimulationSpend(ctx, header.Get(costHeader))
		if code != 200 {
			result.Error = fmt.Sprintf("simulated user answered %d: %s", code, m.h.ProblemCode(answered))
			return "", "", false
		}
		content, _, _ := m.h.ChatContent(answered)
		msg, stop := simulatedTurn(content)
		if len(msg) > simulationMaxText {
			msg = msg[:simulationMaxText]
		}
		return msg, stop, true
	}
	userMsg := strings.TrimSpace(sc.Opening)
	for turn := 1; turn <= maxTurns; turn++ {
		if ctx.Err() != nil {
			return nil, false
		}
		if userMsg == "" {
			msg, stop, ok := nextUser(turn)
			if !ok {
				return nil, false
			}
			if len(history) == 0 && stop != simulationContinue {
				// Nothing has been said yet, so nothing can have ended:
				// the first message counts, a stop alone fails the item.
				if msg == "" {
					result.Error = "the simulated user stopped (" + stop + ") before writing a first message"
					result.LatencyMS = time.Since(started).Milliseconds()
					return nil, false
				}
				stop = simulationContinue
			}
			if stop != simulationContinue {
				end = stop
				break
			}
			if msg == "" {
				end = simulationGaveUp
				break
			}
			userMsg = msg
		}
		history = append(history, map[string]string{"role": "user", "content": userMsg})
		userMsg = ""
		if m.overCeiling(ctx, run, sim) {
			result.Error = ceilingErr
			result.LatencyMS = time.Since(started).Milliseconds()
			return nil, false
		}
		var answer string
		if remote {
			// The team's endpoint answers the conversation so far, as one
			// item <item>.a<turn> of the conversation's session.
			agentItem := fmt.Sprintf("%s.a%d", item.ItemID, turn)
			input, _ := json.Marshal(map[string]any{"messages": history})
			output, found, itemError, err := m.h.RemoteAgentAnswer(itemCtx, run, store.EvalRunItem{ItemID: agentItem, Input: input, SessionID: session, Trial: item.Trial})
			switch {
			case err != nil:
				result.Error = fmt.Sprintf("agent endpoint on turn %d: %s", turn, err)
			case !found:
				result.Error = fmt.Sprintf("agent endpoint answered no output for %s", agentItem)
			case itemError != "":
				result.Error = fmt.Sprintf("agent endpoint on turn %d: %s", turn, m.h.BoundText(itemError, 500))
			}
			if result.Error != "" {
				result.LatencyMS = time.Since(started).Milliseconds()
				return nil, false
			}
			answer = output
		} else {
			call := map[string]any{"model": run.Model, "messages": append(append([]map[string]string{}, system...), history...)}
			if run.CustomerOrg != "" {
				call["max_completion_tokens"] = m.h.EvalCustomerMaxOutputTokens()
			}
			body, _ := json.Marshal(call)
			agentRequest := fmt.Sprintf("%s.a%d", requestID, turn)
			code, header, answered := m.h.InternalCall(itemCtx, "POST", "/v1/chat/completions", body, caller, agentRequest, corekit.SessionHeader, session)
			traceOf(header.Get("Traceparent"), true)
			m.h.AddSimulationSpend(ctx, header.Get(costHeader))
			if code != 200 {
				result.Error = fmt.Sprintf("agent answered %d on turn %d: %s", code, turn, m.h.ProblemCode(answered))
				result.LatencyMS = time.Since(started).Milliseconds()
				return nil, false
			}
			var in, out int64
			answer, in, out = m.h.ChatContent(answered)
			result.InputTokens += in
			result.OutputTokens += out
		}
		history = append(history, map[string]string{"role": "assistant", "content": answer})
		// The simulated user answers even after the last turn: its stop
		// signal says whether the goal was reached within the limit.
		msg, stop, ok := nextUser(turn + 1)
		if !ok {
			return nil, false
		}
		if stop != simulationContinue {
			end = stop
			break
		}
		if msg == "" {
			end = simulationGaveUp
			break
		}
		userMsg = msg
	}
	result.LatencyMS = time.Since(started).Milliseconds()
	turns := 0
	var b strings.Builder
	for _, m := range history {
		if m["role"] == "user" {
			turns++
			b.WriteString("[user] ")
		} else {
			b.WriteString("[agent] ")
		}
		b.WriteString(m["content"])
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "[end: %s after %d turns]", end, turns)
	result.Output = b.String()
	judged, _ := json.Marshal(map[string]any{"messages": history, "simulation": map[string]any{"end": end, "turns": turns, "session_id": session, "scenario": sc}})
	return judged, true
}
