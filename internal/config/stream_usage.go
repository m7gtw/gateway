package config

import "fmt"

// Stream usage modes of models[].stream_usage. A Chat Completions
// stream carries its token usage only when the request asks for it with
// stream_options.include_usage; without it, budgets, TPM, cost and request
// events cannot know what a streamed answer used.
//
// client (the default, also the empty value) leaves that choice to the
// client, as before. inject asks the provider for the usage when the client
// did not, meters it, and removes it from the client's stream, so the client
// receives what it would have received without the option. inject is read
// only while the stream_usage flag is on: that flag is what measures streams
// at all, and a usage the gateway cannot read is not worth asking for.
const (
	StreamUsageClient = "client"
	StreamUsageInject = "inject"
)

// InjectsStreamUsage reports whether the alias asks Chat Completions
// streams for their usage on the client's behalf.
func (m Model) InjectsStreamUsage() bool {
	return m.StreamUsage == StreamUsageInject
}

// validateStreamUsage checks models[].stream_usage whatever the flag says,
// so turning the flag on never activates a value that was never valid.
func validateStreamUsage(m Model) error {
	switch m.StreamUsage {
	case "", StreamUsageClient:
		return nil
	case StreamUsageInject:
	default:
		return fmt.Errorf("model %q: stream_usage must be client or inject", m.ID)
	}
	// An auto-routed alias serves each request from another alias, whose
	// own stream_usage applies; a value here would apply to nothing.
	if m.AutoRoute != nil {
		return fmt.Errorf("model %q: stream_usage applies to the aliases an auto route chooses, not to the auto route itself", m.ID)
	}
	if !m.Supports("chat") {
		return fmt.Errorf("model %q: stream_usage inject applies only to aliases with the chat capability", m.ID)
	}
	return nil
}
