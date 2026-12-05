package consolesession

import "strings"

// ContentAccess is what a session may read of one team's captured content.
type ContentAccess struct {
	Structure, Sent, Reasoning, Media, Received bool
}

// Any reports whether the session reads anything at all of the team.
func (a ContentAccess) Any() bool {
	return a.Structure || a.Sent || a.Reasoning || a.Media || a.Received
}

// Content reports whether the session reads any content, beyond structure.
func (a ContentAccess) Content() bool {
	return a.Sent || a.Reasoning || a.Media || a.Received
}

// Raw reports whether the session may be handed the sent view and the
// answer as the bytes that were exchanged: those carry reasoning and inline
// media, so it takes the three permissions. Anyone with less gets text.
func (a ContentAccess) Raw() bool { return a.Sent && a.Reasoning && a.Media }

// Names lists the views a read covers, for its audit row.
func (a ContentAccess) Names() string {
	var out []string
	for _, v := range []struct {
		on   bool
		name string
	}{{a.Received, "received"}, {a.Sent, "sent"}, {a.Reasoning, "reasoning"}, {a.Media, "media"}} {
		if v.on {
			out = append(out, v.name)
		}
	}
	if len(out) == 0 {
		return "structure"
	}
	return strings.Join(out, "+")
}

// Level names the highest rung the access reaches, for the API and the
// console: received, sent (with reasoning and media), text, structure or
// none.
func (a ContentAccess) Level() string {
	switch {
	case a.Received:
		return "received"
	case a.Raw():
		return "sent"
	case a.Sent:
		return "text"
	case a.Any():
		return "structure"
	}
	return "none"
}
