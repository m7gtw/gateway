package mcpclient

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"unicode"
)

// Progress is one upstream notifications/progress of a tools/call, already
// bounded: a finite progress that increased since the last one, an optional
// finite total and a short message without control characters.
type Progress struct {
	Progress float64
	Total    *float64
	Message  string
}

// maxProgressEvents bounds how many progress notifications one call relays;
// later ones are read and dropped, so a chatty server cannot flood the
// caller. maxProgressMessage bounds the message in runes.
const (
	maxProgressEvents  = 256
	maxProgressMessage = 1024
)

type progressKey struct{}

// WithProgress asks a tools/call made under ctx to request progress from the
// server (a _meta.progressToken of the gateway's own) and hands each valid
// notification for that token to fn, in order, before the result. fn runs
// on the calling goroutine and must not block for long.
func WithProgress(ctx context.Context, fn func(Progress)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, progressKey{}, fn)
}

// WithoutProgressMessages keeps the progress listener of ctx, if any, and
// drops the message of every notification it gets: the progress and total
// still reach it.
func WithoutProgressMessages(ctx context.Context) context.Context {
	fn := progressFrom(ctx)
	if fn == nil {
		return ctx
	}
	return WithProgress(ctx, func(p Progress) {
		p.Message = ""
		fn(p)
	})
}

func progressFrom(ctx context.Context) func(Progress) {
	fn, _ := ctx.Value(progressKey{}).(func(Progress))
	return fn
}

// progressState is the token and listener of the call in flight.
type progressState struct {
	token string
	fn    func(Progress)
	last  float64
	count int
	seen  bool
}

func newProgressState(id int, fn func(Progress)) *progressState {
	// The token is the gateway's own: the caller's token never reaches the
	// server, and one session's calls never share one.
	return &progressState{token: "m7gtw-progress-" + strconv.Itoa(id), fn: fn}
}

// relay hands a notifications/progress message for this call's token to the
// listener. Anything else (another token, a malformed or non-increasing
// value, past the bound) is dropped without failing the call: progress is
// advisory and the result is what the call returns.
func (p *progressState) relay(raw []byte) {
	if p == nil || p.count >= maxProgressEvents {
		return
	}
	var msg struct {
		Method string `json:"method"`
		Params struct {
			Token    json.RawMessage `json:"progressToken"`
			Progress *float64        `json:"progress"`
			Total    *float64        `json:"total"`
			Message  *string         `json:"message"`
		} `json:"params"`
	}
	if json.Unmarshal(raw, &msg) != nil || msg.Method != "notifications/progress" {
		return
	}
	var token string
	if json.Unmarshal(msg.Params.Token, &token) != nil || token != p.token {
		return
	}
	v := msg.Params.Progress
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || p.seen && *v <= p.last {
		return
	}
	out := Progress{Progress: *v}
	if t := msg.Params.Total; t != nil {
		if math.IsNaN(*t) || math.IsInf(*t, 0) || *t < 0 {
			return
		}
		total := *t
		out.Total = &total
	}
	if m := msg.Params.Message; m != nil {
		out.Message = cleanProgressMessage(*m)
	}
	p.last, p.seen = *v, true
	p.count++
	p.fn(out)
}

func cleanProgressMessage(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxProgressMessage {
			break
		}
		if unicode.IsControl(r) {
			r = ' '
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}
