package gateway

import "encoding/json"

// promptInput is a decision input for one prompt, with an optional Chat
// Completions conversation behind it.
func promptInput(text string, messages json.RawMessage, requestID string) autoRouteInput {
	in := autoRouteInput{history: agentHistory{parsed: true}, requestID: requestID}
	if messages != nil {
		in.history = chatHistory(messages, 20000)
	}
	in.history.lastUserText = text
	return in
}

// lastUserText returns the text of the last user message of a Chat
// Completions conversation, bounded.
func lastUserText(raw json.RawMessage, limit int) string {
	return chatHistory(raw, limit).lastUserText
}

// toolLoopStalled reports whether the newest assistant tool call (name and
// arguments) of a Chat Completions conversation repeats at least threshold
// times among the last window calls. Anchoring on the newest call means a
// loop the agent already left does not escalate; only repetition counts
// here, whatever the results said.
func toolLoopStalled(raw json.RawMessage, window, threshold int) bool {
	return historyStalled(chatHistory(raw, 0), window, threshold)
}
