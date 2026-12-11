package gateway

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Trajectory routing (tool_aware_routing). The semantic and
// complexity strategies read the opening prompt, which an agent sends once;
// what changes during a run is what its tools return. This strategy reads
// the newest tool results of the conversation (tool names, the shell
// command inside a shell call, the result text and its error flag) and
// moves the session one tier up or down across auto_route.tiers:
//
//   - overrides go up whatever the score says: the newest failure repeats
//     (same call, same message), the newest result is a critical error, the
//     client just compacted the conversation, or the agent is stuck in a
//     tool loop;
//   - otherwise a signed score of the window decides: failures push up,
//     successful writes and passing checks push down, and a score inside
//     the confidence band is no decision;
//   - a turn nothing decides is served by auto_route.default, where a
//     session also starts.
//
// Everything is decided locally from the request's own bytes; only the
// optional judge calls a model. The scoring is this gateway's own rule set:
// the weights below are tuned so that one failure alone stays undecided and
// a second one, or the same one again, escalates.

type toolClass uint8

const (
	classUnknown toolClass = iota
	classObserve
	classMutate
	classPlan
	classNeutral
	// classVerify is a shell command that checks the work (tests, builds,
	// linters); the operator lists cannot declare it.
	classVerify
)

type errorSeverity uint8

const (
	severityNone errorSeverity = iota
	severitySoft
	severityHard
	severityCritical
)

const (
	weightSoftError     = 0.2
	weightHardError     = 0.5
	weightCriticalError = 1.0
	// A failure followed by a passing check was dealt with: it counts half.
	weightResolvedFactor = 0.5
	weightWrite          = -0.4
	weightPassingCheck   = -0.6
	// weightExploring applies when a full window holds no write and no
	// check: the agent is still looking for where to act.
	weightExploring = 0.3
)

var (
	builtinToolClasses = map[string]toolClass{}
	shellToolNames     = map[string]bool{}
	editorToolNames    = map[string]bool{"str_replace_editor": true, "str_replace_based_edit_tool": true, "text_editor": true}
)

func init() {
	for class, names := range map[toolClass][]string{
		classObserve: {"read", "read_file", "view", "view_file", "open_file", "cat", "grep", "glob", "ls", "list", "list_dir", "list_directory", "list_files", "search", "search_files", "find", "find_files", "file_search", "codebase_search", "grep_search", "webfetch", "web_fetch", "websearch", "web_search", "fetch", "notebookread", "read_many_files", "get_file_contents", "bashoutput", "toolsearch"},
		classMutate:  {"edit", "edit_file", "write", "write_file", "create_file", "multiedit", "multi_edit", "notebookedit", "str_replace", "apply_patch", "patch", "replace", "replace_in_file", "insert", "delete_file", "write_to_file", "apply_diff", "search_replace"},
		classPlan:    {"todowrite", "todo_write", "update_plan", "task", "agent", "exitplanmode", "enterplanmode", "plan", "think", "sequentialthinking"},
	} {
		for _, name := range names {
			builtinToolClasses[name] = class
		}
	}
	for _, name := range []string{"bash", "shell", "sh", "exec", "exec_command", "execute_command", "run_command", "run_terminal_cmd", "run_shell_command", "terminal", "local_shell", "container.exec"} {
		shellToolNames[name] = true
	}
}

// Shell commands by what their first words do. A compound line is a check
// when any part checks, else a write when any part writes, else a read when
// every part reads.
var (
	shellVerify = map[string]bool{"pytest": true, "py.test": true, "tox": true, "jest": true, "vitest": true, "tsc": true, "eslint": true, "ruff": true, "mypy": true, "flake8": true, "pylint": true, "rspec": true, "phpunit": true, "ctest": true, "golangci-lint": true, "staticcheck": true, "shellcheck": true}
	// A script or target runs a check only when its name says so: "make
	// clean" and "npm run dev" verify nothing.
	checkTargets = lazyregexp.New(`^(?:test|tests|check|lint|build|typecheck|type-check|tsc|vet|verify|ci|all|compile)\b`)
	shellObserve = map[string]bool{"ls": true, "cat": true, "head": true, "tail": true, "grep": true, "rg": true, "find": true, "fd": true, "tree": true, "wc": true, "stat": true, "file": true, "pwd": true, "which": true, "less": true, "diff": true, "du": true, "df": true, "ps": true, "env": true, "jq": true, "type": true, "awk": true, "sort": true, "uniq": true, "cut": true, "nl": true}
	shellMutate  = map[string]bool{"mv": true, "cp": true, "rm": true, "mkdir": true, "rmdir": true, "touch": true, "chmod": true, "chown": true, "ln": true, "tee": true, "patch": true, "apply_patch": true, "gofmt": true, "prettier": true, "black": true, "truncate": true}
	// Two-word commands: the tool and its verb.
	shellVerbs = map[string]map[string]toolClass{
		"go":      {"test": classVerify, "vet": classVerify, "build": classVerify, "mod": classMutate, "get": classMutate, "generate": classMutate, "fmt": classMutate, "list": classObserve, "doc": classObserve, "env": classObserve, "version": classObserve},
		"cargo":   {"test": classVerify, "check": classVerify, "build": classVerify, "clippy": classVerify, "add": classMutate, "fmt": classMutate},
		"npm":     {"test": classVerify, "t": classVerify, "install": classMutate, "i": classMutate, "ci": classMutate, "uninstall": classMutate, "ls": classObserve},
		"yarn":    {"test": classVerify, "lint": classVerify, "build": classVerify, "add": classMutate, "install": classMutate, "remove": classMutate},
		"pnpm":    {"test": classVerify, "lint": classVerify, "build": classVerify, "add": classMutate, "install": classMutate, "remove": classMutate},
		"bun":     {"test": classVerify, "add": classMutate, "install": classMutate},
		"npx":     {"jest": classVerify, "vitest": classVerify, "tsc": classVerify, "eslint": classVerify, "playwright": classVerify},
		"dotnet":  {"test": classVerify, "build": classVerify},
		"pip":     {"install": classMutate, "uninstall": classMutate, "list": classObserve, "show": classObserve},
		"pip3":    {"install": classMutate, "uninstall": classMutate, "list": classObserve, "show": classObserve},
		"git":     {"status": classObserve, "diff": classObserve, "log": classObserve, "show": classObserve, "branch": classObserve, "blame": classObserve, "grep": classObserve, "ls-files": classObserve, "add": classMutate, "commit": classMutate, "apply": classMutate, "checkout": classMutate, "switch": classMutate, "merge": classMutate, "rebase": classMutate, "stash": classMutate, "mv": classMutate, "rm": classMutate, "restore": classMutate, "reset": classMutate, "cherry-pick": classMutate, "revert": classMutate},
		"sed":     {"-i": classMutate, "-n": classObserve},
		"python":  {"-m": classUnknown},
		"python3": {"-m": classUnknown},
	}
	pythonModules = map[string]toolClass{"pytest": classVerify, "unittest": classVerify, "mypy": classVerify, "ruff": classVerify, "pip": classMutate}
	shellEnvWord  = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_]*=`)
	// File-descriptor plumbing (2>&1, >&2, &>/dev/null) is neither a
	// separator nor a write to a file.
	shellFDRedirect = lazyregexp.New(`[0-9]*>&[0-9-]+|&>>?\s*/dev/null|[0-9]*>>?\s*/dev/null`)
)

// splitShell cuts a command line at &&, ||, ;, |, & and line breaks that
// are outside quotes, and reports for each part whether it redirects its
// output to a file.
func splitShell(line string) (parts []string, writes []bool) {
	line = shellFDRedirect.ReplaceAllString(line, " ")
	var quote byte
	start, redirected := 0, false
	cut := func(end int) {
		if part := strings.TrimSpace(line[start:end]); part != "" && len(parts) < 32 {
			parts, writes = append(parts, part), append(writes, redirected)
		}
		redirected = false
	}
	for i := 0; i < len(line); i++ {
		ch := line[i]
		switch {
		case quote != 0:
			if ch == '\\' && quote == '"' {
				i++
			} else if ch == quote {
				quote = 0
			}
		case ch == '\\':
			i++
		case ch == '\'' || ch == '"':
			quote = ch
		case ch == '>':
			redirected = true
		case ch == ';' || ch == '\n' || ch == '|' || ch == '&':
			cut(i)
			start = i + 1
		}
	}
	cut(len(line))
	return parts, writes
}

// classifyShell names what a shell command line does.
func classifyShell(line string) toolClass {
	verify, mutate, observe, parts := false, false, 0, 0
	segments, writes := splitShell(line)
	for n, part := range segments {
		words := strings.Fields(part)
		for len(words) > 0 && (shellEnvWord.MatchString(words[0]) || words[0] == "sudo" || words[0] == "time" || words[0] == "exec" || words[0] == "command") {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		parts++
		tool := strings.ToLower(baseName(words[0]))
		if tool == "cd" || tool == "export" || tool == "set" || tool == "source" || tool == "echo" || tool == "true" {
			parts--
			continue
		}
		class := classUnknown
		switch {
		case writes[n]:
			// Output sent to a file is a write, whatever produced it.
			class = classMutate
		case tool == "make":
			if len(words) == 1 || checkTargets.MatchString(strings.ToLower(words[len(words)-1])) {
				class = classVerify
			}
		case (tool == "npm" || tool == "yarn" || tool == "pnpm" || tool == "bun") && len(words) > 2 && strings.ToLower(words[1]) == "run":
			if checkTargets.MatchString(strings.ToLower(words[2])) {
				class = classVerify
			}
		case shellVerify[tool]:
			class = classVerify
		case shellObserve[tool]:
			class = classObserve
		case shellMutate[tool]:
			class = classMutate
		default:
			if verbs := shellVerbs[tool]; verbs != nil && len(words) > 1 {
				verb := strings.ToLower(words[1])
				class = verbs[verb]
				if (tool == "python" || tool == "python3") && verb == "-m" && len(words) > 2 {
					class = pythonModules[strings.ToLower(words[2])]
				}
			}
		}
		switch class {
		case classVerify:
			verify = true
		case classMutate:
			mutate = true
		case classObserve:
			observe++
		}
	}
	switch {
	case verify:
		return classVerify
	case mutate:
		return classMutate
	case parts > 0 && observe == parts:
		return classObserve
	}
	return classUnknown
}

// Error patterns. The flag a surface carries (Anthropic's is_error, a shell
// exit code) always counts. Text is read only where it is the tool's own
// verdict: the output of a shell command that is not a plain read, or a
// result that opens with an error label; a file an agent reads may well
// contain the word "error".
var (
	errorLabel    = lazyregexp.New(`(?i)^\s*(error|fatal|failed|failure|exception)\b\s*[:!(\-]`)
	hardErrorText = lazyregexp.New(`(?im)\bexit(?:ed with)?[ _](?:code|status):? ?[1-9]\d*|traceback \(most recent call last\)|command not found|no such file or directory|permission denied|\bsyntaxerror\b|^--- fail|^\s*(?:error|fatal|fatal error)(?:\[\w+\])?:|npm err!|compilation failed|build failed|\b[1-9]\d* (?:tests? )?failed\b|assertionerror`)
	// A test runner's own verdict line is upper case; "error handling done"
	// in a build log is not one.
	verdictLine    = lazyregexp.New(`(?m)^(?:FAIL|FAILED|ERROR)\b`)
	softErrorText  = lazyregexp.New(`(?i)\bwarning\b|deprecat|no matches found|\b0 results\b|timed out|not found`)
	criticalErrors = []string{"panic:", "segmentation fault", "core dumped", "out of memory", "cannot allocate memory", "no space left on device", "internal compiler error"}
	digitRuns      = lazyregexp.New(`[0-9]+`)
)

type scoredResult struct {
	class    toolClass
	severity errorSeverity
	// failure identifies a failing result for the repeat check: its call
	// and its message. Empty when the result carries neither.
	failure string
}

// operatorToolClasses folds the operator lists into one lookup.
func operatorToolClasses(t config.TrajectoryRouting) map[string]toolClass {
	c := t.ToolClasses
	if c == nil {
		return nil
	}
	out := map[string]toolClass{}
	for class, names := range map[toolClass][]string{classObserve: c.Observe, classMutate: c.Mutate, classPlan: c.Plan, classNeutral: c.Neutral} {
		for _, name := range names {
			out[config.TrajectoryToolName(name)] = class
		}
	}
	return out
}

func classifyResult(r agentToolResult, operator map[string]toolClass) scoredResult {
	name := config.TrajectoryToolName(r.name)
	out := scoredResult{}
	shell := false
	if class, declared := operator[name]; declared {
		out.class = class
	} else if shellToolNames[name] {
		shell = true
		out.class = classifyShell(r.command)
	} else if editorToolNames[name] {
		out.class = classMutate
		if strings.EqualFold(r.subAction, "view") {
			out.class = classObserve
		}
	} else {
		out.class = builtinToolClasses[name]
	}
	if out.class == classNeutral {
		return out
	}
	verdict := shell && out.class != classObserve
	lower := ""
	if r.flagged || verdict {
		lower = strings.ToLower(r.text)
	}
	switch {
	case (r.flagged || verdict) && slices.ContainsFunc(criticalErrors, func(p string) bool { return strings.Contains(lower, p) }):
		out.severity = severityCritical
	case r.flagged || errorLabel.MatchString(r.text) || verdict && (hardErrorText.MatchString(r.text) || verdictLine.MatchString(r.text)):
		out.severity = severityHard
	case verdict && softErrorText.MatchString(r.text):
		out.severity = severitySoft
	}
	if text := digitRuns.ReplaceAllString(strings.Join(strings.Fields(r.text), " "), "#"); out.severity >= severityHard && (r.signature != "" || text != "") {
		// The same call failing with the same message, whatever its timings
		// and counters: a test that now fails for another reason is progress,
		// not a repeat.
		out.failure = r.signature + "\x00" + text
	}
	return out
}

// trajectorySignal is what one turn's history says.
type trajectorySignal struct {
	// direction is +1 (up), -1 (down) or 0 (no decision).
	direction int
	// source is override, signals or "" for no decision; miss says why
	// nothing was decided.
	source, override, miss string
	confidence             float64
	results                int
	signals                []string
	// turn identifies the request's turn within its session (never 0 once
	// set).
	turn uint32
}

// scoreTrajectory reads the window. stalled is the stall_escalation verdict
// of the same history, decided by the caller.
func scoreTrajectory(h agentHistory, t config.TrajectoryRouting, stalled bool) trajectorySignal {
	if !h.parsed {
		return trajectorySignal{miss: "unreadable"}
	}
	window := h.results
	if n := t.EffectiveWindow(); len(window) > n {
		window = window[len(window)-n:]
	}
	out := trajectorySignal{results: len(window)}
	for _, marker := range t.CompactionMarkers() {
		// Only the turn right after the compaction: once tools ran again
		// the history speaks for itself.
		if h.resultsAfter == 0 && h.newestUserText != "" && strings.Contains(h.newestUserText, strings.TrimSpace(marker)) {
			out.direction, out.source, out.override, out.confidence = 1, "override", "compaction", 1
			out.signals = []string{"compaction marker"}
			return out
		}
	}
	if stalled {
		// Read from the calls alone, so it holds whatever the results are.
		out.direction, out.source, out.override, out.confidence = 1, "override", "stalled_loop", 1
		out.signals = []string{"stalled tool loop"}
		return out
	}
	if len(window) == 0 {
		out.miss = "no_tool_history"
		return out
	}
	operator := operatorToolClasses(t)
	scored := make([]scoredResult, len(window))
	lastPass := -1
	for i, r := range window {
		if r.opaque {
			// Content the router cannot read decides nothing, and a guess
			// here could send an image turn to the wrong tier.
			out.miss = "unreadable"
			return out
		}
		scored[i] = classifyResult(r, operator)
		if scored[i].class == classVerify && scored[i].severity < severityHard {
			lastPass = i
		}
	}
	newest := scored[len(scored)-1]
	if newest.severity == severityCritical && t.CriticalErrorOverride() {
		out.direction, out.source, out.override, out.confidence = 1, "override", "critical_error", 1
		out.signals = append(out.signals, "critical error")
		return out
	}
	if newest.failure != "" && t.RepeatedFailureOverride() {
		for _, earlier := range scored[:len(scored)-1] {
			if earlier.failure == newest.failure {
				out.direction, out.source, out.override, out.confidence = 1, "override", "repeated_failure", 1
				out.signals = append(out.signals, "repeated failure")
				return out
			}
		}
	}
	raw := 0.0
	counts := map[string]int{}
	known, acting, failed := 0, 0, false
	for i, r := range scored {
		failed = failed || r.severity >= severityHard
		weight := 0.0
		switch r.severity {
		case severitySoft:
			weight, counts["soft errors"] = weightSoftError, counts["soft errors"]+1
		case severityHard:
			weight, counts["errors"] = weightHardError, counts["errors"]+1
		case severityCritical:
			weight, counts["critical errors"] = weightCriticalError, counts["critical errors"]+1
		}
		if i < lastPass && r.severity >= severityHard {
			weight *= weightResolvedFactor
		}
		if r.severity < severityHard {
			// A warning does not undo a write or a check that went through.
			switch r.class {
			case classMutate:
				weight, counts["writes"] = weight+weightWrite, counts["writes"]+1
			case classVerify:
				weight, counts["passing checks"] = weight+weightPassingCheck, counts["passing checks"]+1
			}
		}
		if r.class != classUnknown || r.severity != severityNone {
			known++
		}
		if r.class == classMutate || r.class == classVerify {
			acting++
		}
		raw += weight
	}
	if known == 0 {
		out.miss = "unknown_tools"
		return out
	}
	// A failure while looking around (a file that is not there) is part of
	// looking around: the two do not add up to an escalation.
	if acting == 0 && !failed && len(scored) >= 3 && len(scored) == t.EffectiveWindow() {
		raw += weightExploring
		out.signals = append(out.signals, "exploring")
	}
	for _, label := range []string{"critical errors", "errors", "soft errors", "writes", "passing checks"} {
		if n := counts[label]; n > 0 {
			out.signals = append(out.signals, fmt.Sprintf("%s ×%d", label, n))
		}
	}
	out.confidence = math.Round(math.Tanh(raw)*10000) / 10000
	threshold := t.EffectiveConfidenceThreshold()
	switch {
	case out.confidence >= threshold:
		out.direction, out.source = 1, "signals"
	case out.confidence <= -threshold:
		out.direction, out.source = -1, "signals"
	default:
		out.miss = "ambiguous"
	}
	return out
}

// historyStalled reports whether the newest assistant tool call (name and
// arguments) repeats at least threshold times among the last window calls.
func historyStalled(h agentHistory, window, threshold int) bool {
	recent := h.calls
	if len(recent) > window {
		recent = recent[:window]
	}
	if len(recent) < threshold {
		return false
	}
	repeats := 0
	for _, call := range recent {
		if call == recent[0] {
			repeats++
		}
	}
	return repeats >= threshold
}

// turnFingerprint tells one turn of a session from a repeat of it: the
// length of the conversation, its newest tool call and result, and the last
// user text. A conversation only grows between turns, so two turns differ.
func turnFingerprint(h agentHistory) uint32 {
	sum := fnv.New32a()
	fmt.Fprintf(sum, "%d\x00%d\x00%s\x00", h.items, len(h.results), h.lastUserText)
	if len(h.calls) > 0 {
		_, _ = sum.Write([]byte(h.calls[0]))
	}
	if n := len(h.results); n > 0 {
		_, _ = sum.Write([]byte{0})
		_, _ = sum.Write([]byte(h.results[n-1].text))
	}
	if v := sum.Sum32(); v != 0 {
		return v
	}
	return 1
}

// Tier positions are indexes into config.ComplexityTiers.

func configuredTiers(a *config.AutoRoute) []int {
	var out []int
	for i, tier := range config.ComplexityTiers {
		if a.Tiers[tier] != "" {
			out = append(out, i)
		}
	}
	return out
}

// defaultTier is the tier a session starts on: the lowest one whose alias
// is the route's default (validation guarantees there is one).
func defaultTier(a *config.AutoRoute) int {
	for i, tier := range config.ComplexityTiers {
		if a.Tiers[tier] == a.Default {
			return i
		}
	}
	return 0
}

// stepTier is the next configured tier above (+1) or below (-1) position,
// or position itself at either end.
func stepTier(a *config.AutoRoute, position, direction int) int {
	for i := position + direction; i >= 0 && i < len(config.ComplexityTiers); i += direction {
		if a.Tiers[config.ComplexityTiers[i]] != "" {
			return i
		}
	}
	return position
}

// trajectoryStep is the outcome of one turn on the session's state.
type trajectoryStep struct {
	// position is the tier that serves, or -1 for the default route.
	position int
	reason   string
	// moved is +1 or -1 when the tier changed this turn.
	moved         int
	holdRemaining int
	next          trajectoryState
}

// advanceTrajectory applies one turn's signal to the session state. A hold
// freezes the tier: the turns it covers are served where the session is,
// whatever their history says. state.valid false is a session's first turn
// or a request without a session; it starts on the default tier.
func advanceTrajectory(a *config.AutoRoute, state trajectoryState, sig trajectorySignal) trajectoryStep {
	def := defaultTier(a)
	position, hold := sessionPosition(a, state)
	h := a.EffectiveTrajectory().EffectiveHold()
	step := trajectoryStep{position: position, reason: sig.source}
	switch {
	case state.valid && sig.turn != 0 && state.turn == sig.turn:
		// The same turn again (a client retry, a parallel request): it is
		// served as it was and uses no turn of a hold.
		step.reason = "repeat"
		if state.servedDefault {
			step.position = -1
		}
		step.holdRemaining = hold
		step.next = state
		return step
	case hold > 0:
		hold--
		step.reason = "hold"
	case sig.direction > 0:
		if next := stepTier(a, position, 1); next != position {
			position, hold, step.moved = next, h.EffectiveEscalationTurns(), 1
		}
		step.position = position
	case sig.direction < 0:
		if next := stepTier(a, position, -1); next != position {
			position, hold, step.moved = next, h.MinCheaperTurns, -1
		}
		step.position = position
	default:
		// Nothing decided: the default serves, and the session is back on
		// its tier. Coming down to it is a move to a cheaper tier.
		switch {
		case position > def:
			hold, step.moved = h.MinCheaperTurns, -1
		case position < def:
			step.moved = 1
		}
		position, step.position, step.reason = def, -1, "default"
	}
	step.holdRemaining = hold
	step.next = trajectoryState{valid: true, position: position, hold: hold, turn: sig.turn, servedDefault: step.position < 0}
	return step
}

// sessionPosition is where a session stands: its stored tier while that
// tier is still configured, else the default tier with no hold.
func sessionPosition(a *config.AutoRoute, state trajectoryState) (int, int) {
	if state.valid && state.position < len(config.ComplexityTiers) && a.Tiers[config.ComplexityTiers[state.position]] != "" {
		return state.position, state.hold
	}
	return defaultTier(a), 0
}

// trajectoryJudgeText is what the optional judge rates: the user's last instruction
// and the shape of the recent tool results. Tool output is never sent.
func trajectoryJudgeText(h agentHistory, t config.TrajectoryRouting) string {
	var b strings.Builder
	b.WriteString(h.lastUserText)
	window := h.results
	if n := t.EffectiveWindow(); len(window) > n {
		window = window[len(window)-n:]
	}
	if len(window) > 0 {
		b.WriteString("\n\nThe agent working on this just ran these tools, oldest first:\n")
		operator := operatorToolClasses(t)
		for i, r := range window {
			scored := classifyResult(r, operator)
			class := [...]string{"other", "read", "write", "plan", "other", "check"}[scored.class]
			outcome := [...]string{"ok", "warning", "error", "critical error"}[scored.severity]
			fmt.Fprintf(&b, "%d. %s: %s\n", i+1, class, outcome)
		}
	}
	return b.String()
}

// trajectoryDecision routes one turn. session is nil for a request without
// a usable session identifier: it is judged on its own history, from the
// default tier, and nothing is kept.
func (s *Server) trajectoryDecision(ctx context.Context, d autoRouteDecision, c *config.Config, k *config.Key, model *config.Model, in autoRouteInput, permitted func(string) bool) autoRouteDecision {
	a := model.AutoRoute
	t := a.EffectiveTrajectory()
	stalled := false
	if st := a.StallEscalation; st != nil {
		stalled = historyStalled(in.history, st.EffectiveWindow(), st.EffectiveRepeatThreshold())
	}
	sig := scoreTrajectory(in.history, t, stalled)
	sig.turn = turnFingerprint(in.history)
	state := trajectoryState{}
	switch {
	case in.testState != nil:
		state = *in.testState
	case in.session != nil:
		state = s.trajectory.load(c, model.ID, *in.session)
	}
	d.Strategy, d.Signals, d.Detail, d.Override = config.AutoRouteTrajectory, sig.signals, sig.miss, sig.override
	d.Score, d.WindowResults, d.Stateless = sig.confidence, sig.results, in.session == nil
	position, hold := sessionPosition(a, state)
	repeat := state.valid && state.turn == sig.turn
	if cl := a.Classifier; cl != nil && sig.miss == "ambiguous" && hold == 0 && !repeat {
		// The judge names a tier; like any other signal it moves the
		// session one step towards it.
		d.Classifier = &classifierOutcome{Mode: cl.Mode, Outcome: "failed"}
		tier, err := s.classifyTier(ctx, k, model, trajectoryJudgeText(in.history, t), in.requestID+".classify")
		if err == nil {
			d.Classifier.Outcome, d.Classifier.Tier = "decided", tier
			sig.direction = max(-1, min(1, slices.Index(config.ComplexityTiers, tier)-position))
			sig.source, sig.miss, d.Detail = "judge", "", ""
			if sig.direction == 0 {
				// The judge agrees with where the session is: stay.
				step := trajectoryStep{position: position, reason: "judge", next: trajectoryState{valid: true, position: position, turn: sig.turn}}
				return s.finishTrajectory(d, c, model, in, state, step, permitted)
			}
		} else {
			d.Classifier.Error, d.Detail = err.Error(), "judge_failed"
			if err.Error() != "circuit_open" {
				s.log.WarnContext(ctx, "auto_route_classifier_failed", "model", model.ID, "classifier", cl.Model, "cause", err.Error())
			}
		}
	} else if a.Classifier != nil {
		d.Classifier = &classifierOutcome{Mode: a.Classifier.Mode, Outcome: "skipped"}
	}
	return s.finishTrajectory(d, c, model, in, state, advanceTrajectory(a, state, sig), permitted)
}

// finishTrajectory maps the step to an alias, applies the key's access and
// writes the session state.
func (s *Server) finishTrajectory(d autoRouteDecision, c *config.Config, model *config.Model, in autoRouteInput, state trajectoryState, step trajectoryStep, permitted func(string) bool) autoRouteDecision {
	a := model.AutoRoute
	d.Reason, d.HoldRemaining = step.reason, step.holdRemaining
	if step.position >= 0 {
		d.Tier = config.ComplexityTiers[step.position]
		alias := a.Tiers[d.Tier]
		if !permitted(alias) {
			// As in complexity: a tier the key may not call falls to the
			// default, never to another tier, and leaves no hold behind.
			d.Reason, d.Tier, d.HoldRemaining = "tier_not_permitted", "", 0
			s.gateModality(c, a, &d, in.modalities, permitted)
			return d
		}
		d.Route, d.Target = d.Tier, alias
	}
	switch {
	case step.moved > 0:
		d.Direction = "up"
	case step.moved < 0:
		d.Direction = "down"
	}
	if d.Target == "" {
		return d
	}
	// A move for the request's input serves this turn only: the session
	// keeps the tier it was decided on, and the cache transition names the
	// alias that really serves.
	s.gateModality(c, a, &d, in.modalities, permitted)
	if d.Modality != nil && d.Modality.Refused != "" {
		return d
	}
	if in.session != nil {
		step.next.visit(state, d.Target)
		d.Transition = step.next.transition
		if !in.dryRun {
			s.trajectory.save(c, model, *in.session, step.next)
		}
	}
	return d
}
