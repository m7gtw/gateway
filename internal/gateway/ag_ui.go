package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// AG-UI agent gateway. An AG-UI agent is one endpoint: the client posts a
// RunAgentInput and reads a stream of events. The gateway authenticates the
// caller with its key, checks the agent's teams like an A2A agent, forwards
// the input as sent with the agent's credential and relays the events as
// they come, without interpreting them, so event types a later protocol
// revision adds pass unchanged.
//
// The protocol has no caller identity, and an agent keeps its conversation
// state per threadId, which the client chooses. Behind one credential the
// agent cannot tell teams apart, so the gateway binds each thread to the
// team that first names it. Bindings share the A2A table as "context"
// references of the agent: a thread is the conversation context of AG-UI,
// and an agent speaks one protocol.
//
// Ownership compares thread IDs as the client wrote them, except for case
// (Unicode simple folding, as foldName): IDs that differ only in case are
// one thread, since an agent that keeps
// threads under a case-insensitive key (a UUID column) would resolve both
// to the same conversation. Any other rewriting an agent applies to the ID
// is outside what the gateway can see; the documentation asks agents to
// treat threadId as an opaque exact string.

const (
	// aguiAccept asks the agent for Server-Sent Events. The binary event
	// encoding the protocol also defines is not relayed.
	aguiAccept       = "text/event-stream"
	aguiProbeTimeout = 10 * time.Second
)

var aguiThreadFold = a2aKeyFold("threadId")

// aguiThread reads the thread a RunAgentInput names. The member is read by
// exact name in the two spellings the protocol's SDKs accept; any other
// spelling, or more than one, is refused, since the agent might read a
// different thread than the one the gateway checked. A non-empty detail
// says why the input was refused.
func aguiThread(raw []byte) (thread, detail string) {
	const invalid = "The body must be one JSON object: an AG-UI RunAgentInput"
	// Invalid UTF-8 is refused: the decoder would replace it, and the
	// agent might drop it, so the two could read different threads.
	if !utf8.Valid(raw) {
		return "", invalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", invalid
	}
	named := 0
	for dec.More() {
		tok, err := dec.Token()
		name, isName := tok.(string)
		var value json.RawMessage
		if err != nil || !isName || dec.Decode(&value) != nil {
			return "", invalid
		}
		if a2aKeyFold(name) != aguiThreadFold {
			continue
		}
		named++
		if name != "threadId" && name != "thread_id" || json.Unmarshal(value, &thread) != nil {
			return "", "threadId must be a string member named threadId"
		}
	}
	if _, err := dec.Token(); err != nil {
		return "", invalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", invalid
	}
	switch {
	case named == 0 || thread == "":
		return "", "threadId is required"
	case named > 1:
		return "", "threadId is named more than once"
	case len(thread) > a2aRefMaxBytes:
		return "", "threadId is limited to 256 bytes"
	case thread != strings.TrimSpace(thread) || strings.ContainsFunc(thread, func(r rune) bool { return unicode.IsControl(r) || r == utf8.RuneError }):
		// Characters an agent may trim or drop, and that storage refuses.
		return "", "threadId must not contain control characters or surrounding spaces"
	}
	return thread, ""
}

// aguiThreadRef is the binding of a thread: its ID with case folded. A
// folded rune is never above the one it replaces, so the ID never grows.
func aguiThreadRef(thread string) store.A2ARef {
	return store.A2ARef{Kind: "context", ID: foldName(thread)}
}

// aguiAdmit binds the run's thread to the caller's team before the agent
// is called and, in multi-tenant mode, refuses a thread another team owns.
// A thread that cannot be bound is not run: an unbound thread could be
// claimed by another team later. ok false means the call was answered.
func (s *Server) aguiAdmit(w http.ResponseWriter, r *http.Request, k *config.Key, a *config.Agent, thread string) bool {
	if s.store == nil {
		return true
	}
	refs := []store.A2ARef{aguiThreadRef(thread)}
	ctx, cancel := s.admissionStepContext(r.Context(), "ag_ui_thread", 3*time.Second)
	defer cancel()
	// The first team to name a thread owns it: the insert never moves a
	// bound thread, so reading after it settles a concurrent first claim.
	// Single-tenant mode binds too, so turning multi-tenant mode on keeps
	// every thread with the team that started it.
	err := s.store.BindA2A(ctx, a.ID, k.Team, k.ID, refs)
	multiTenant := corekit.OrganizationAdminsEnabled(s.current(r))
	var owners map[store.A2ARef]string
	if err == nil && multiTenant {
		owners, err = s.store.A2AOwners(ctx, a.ID, refs)
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Thread ownership could not be recorded", err)
		return false
	}
	if multiTenant && owners[refs[0]] != k.Team {
		problem(w, 404, "thread_not_found", "Thread not found")
		return false
	}
	return true
}

func (s *Server) runAGUIAgent(w http.ResponseWriter, r *http.Request) {
	k, a, ok := s.agentFor(w, r, config.AgentProtocolAGUI)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, a2aMaxBody+1))
	if err != nil || len(raw) > a2aMaxBody {
		problem(w, 413, "request_too_large", "AG-UI run inputs are limited to 4 MiB")
		return
	}
	thread, detail := aguiThread(raw)
	if detail != "" {
		problem(w, 400, "invalid_run_input", detail)
		return
	}
	if !s.aguiAdmit(w, r, k, a, thread) {
		return
	}
	// The agent's guardrails, before it is called (guardrail_agents.go).
	if raw, ok = s.aguiGuardRun(w, r, a, raw); !ok {
		return
	}
	charge, ok := s.reserveCall(w, r, func() quotaCall { return agentQuotaCall(a) })
	if !ok {
		return
	}
	defer s.settleCall(r, charge)
	charge.send()
	resp, err := s.agentRequest(r.Context(), a, http.MethodPost, a.URL, raw, aguiAccept, "")
	if err != nil {
		s.failAs(w, r, "ag_ui_agent_failed", 502, "agent_unavailable", "The agent could not be reached", err)
		return
	}
	defer resp.Body.Close()
	// Only a run's completed event stream proves it; any other answer is
	// a refusal before work by its status, or unknown.
	charge.answer(resp.StatusCode, false)
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		s.failAs(w, r, "ag_ui_agent_redirect_refused", 502, "agent_unavailable", "The agent redirected; refused", errAgentRedirect)
		return
	}
	s.logRemoteResponse(r.Context(), "ag_ui_response_failed", "agent", a.ID, resp.StatusCode)
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300 && eventStream(resp.Header):
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		charge.answer(resp.StatusCode, s.relayStream(w, r, resp.Body, a.ID))
	case aguiClientError(resp.StatusCode):
		// The agent refused this input: its status and answer are the
		// client's, unless the answer quotes the agent's credential.
		secret := ""
		if a.SecretEnv != "" {
			secret = config.Secret(a.SecretEnv)
		}
		// The refusal is finite: an agent that stalls after its headers
		// is cut. The read goes past the relayed bound by the credential's
		// length, so one straddling the cut is still seen whole.
		stall := time.AfterFunc(aguiProbeTimeout, func() { _ = resp.Body.Close() })
		body, err := io.ReadAll(io.LimitReader(resp.Body, int64(aguiErrorMaxBody+2*len(secret)+1)))
		if !stall.Stop() || err != nil {
			s.failAs(w, r, "ag_ui_agent_failed", 502, "agent_unavailable", "The agent's refusal could not be read", errAgentStalled)
			return
		}
		if quotesSecret(body, secret) {
			s.failAs(w, r, "ag_ui_agent_failed", 502, "agent_unavailable", "The agent refused the run", errAgentEchoedCredential)
			return
		}
		// A truncated answer is no longer the JSON document it was.
		whole := len(body) <= aguiErrorMaxBody
		body = body[:min(len(body), aguiErrorMaxBody)]
		contentType := "text/plain; charset=utf-8"
		if media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); whole && err == nil && (media == "application/json" || strings.HasSuffix(media, "+json")) {
			contentType = "application/json"
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// gateway:problem-logged ag_ui_response_failed owns finite upstream HTTP failure metadata
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
	case resp.StatusCode >= 400:
		// A refused credential (401, 403, 407) is the operator's to fix and
		// would read as the caller's own key being refused; a server error
		// may describe the agent's internals. Neither body is relayed.
		// gateway:problem-logged ag_ui_response_failed owns finite upstream HTTP failure metadata
		problem(w, 502, "agent_unavailable", "The agent failed or refused the gateway's credential")
	default:
		s.failAs(w, r, "ag_ui_agent_failed", 502, "agent_unavailable", "The agent answered without an event stream", errAgentNoStream)
	}
}

// aguiErrorMaxBody bounds an agent's refusal relayed to the client.
const aguiErrorMaxBody = 64 << 10

// quotesSecret reports whether body holds secret as written or as a JSON
// string would carry it (escaped, with or without an escaped solidus).
func quotesSecret(body []byte, secret string) bool {
	if secret == "" {
		return false
	}
	forms := [][]byte{[]byte(secret)}
	if quoted, err := json.Marshal(secret); err == nil {
		escaped := quoted[1 : len(quoted)-1]
		forms = append(forms, escaped, bytes.ReplaceAll(escaped, []byte("/"), []byte(`\/`)))
	}
	for _, form := range forms {
		if bytes.Contains(body, form) {
			return true
		}
	}
	return false
}

// aguiClientError reports whether an agent's status is about the client's
// input, so that the client should see it.
func aguiClientError(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusUnauthorized && status != http.StatusForbidden && status != http.StatusProxyAuthRequired
}

var (
	errAgentRedirect         = &agentError{"agent redirect refused by outbound policy"}
	errAgentNoStream         = &agentError{"agent answered a run without text/event-stream"}
	errAgentEchoedCredential = &agentError{"agent answer quoted its credential; not relayed"}
	errAgentStalled          = &agentError{"agent refusal stalled or failed while being read"}
)

// probeAGUIAgent checks an AG-UI agent's endpoint without starting a run.
// The protocol has no discovery document, so the probe is a GET with the
// agent's credential: an endpoint that only takes POST answers 405, which
// proves the address and the route; 401 or 403 means the credential was
// refused; anything else is reported with its status.
func (s *Server) probeAGUIAgent(ctx context.Context, a *config.Agent) map[string]any {
	// timeout-policy:outbound a connection test from the console; no gateway setting governs it
	ctx, cancel := context.WithTimeout(ctx, aguiProbeTimeout)
	defer cancel()
	out := map[string]any{"ok": false, "protocol": config.AgentProtocolAGUI}
	resp, err := s.agentRequest(ctx, a, http.MethodGet, a.URL, nil, aguiAccept, "")
	if err != nil {
		out["error"] = "agent endpoint unreachable"
		return out
	}
	defer resp.Body.Close()
	out["status"] = resp.StatusCode
	switch {
	case resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode >= 200 && resp.StatusCode < 300:
		out["ok"] = true
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		out["error"] = "agent refused the credential"
	case resp.StatusCode == http.StatusNotFound:
		out["error"] = "no agent at this URL"
	default:
		out["error"] = "agent endpoint answered an unexpected status"
	}
	return out
}
