package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// A2A task and context isolation. The gateway calls an
// agent with one credential, so the agent's tasks and contexts are not
// separated by caller. Every task and context ID the agent returns, in the
// protocol positions of its answer to a message, is bound to the calling
// key's team; in multi-tenant mode (organization_admins) a call naming an
// ID bound to another team, or a task ID never bound, answers 404 like an
// unknown task, and ListTasks shows only the caller's tasks. Bindings are
// written in both modes, so turning the mode on keeps existing tasks
// reachable by their owner.

var (
	a2aTaskMethods    = map[string]bool{"tasks/get": true, "tasks/cancel": true, "tasks/resubscribe": true, "GetTask": true, "CancelTask": true, "SubscribeToTask": true}
	a2aMessageMethods = map[string]bool{"message/send": true, "message/stream": true, "SendMessage": true, "SendStreamingMessage": true}
)

const (
	a2aRefMaxBytes   = 256
	a2aEventMaxBytes = 4 << 20
)

// a2aCall is what a JSON-RPC call names: the tasks it addresses or
// references and the context it continues. ambiguous marks params whose
// names the gateway and the agent could read differently.
type a2aCall struct {
	method    string
	tasks     []string
	contexts  []string
	list      bool
	ambiguous bool
}

// a2aKeys are the member names an ID is read from, in every spelling an
// A2A server accepts (JSON camelCase and protobuf snake_case). Any other
// spelling of the same name (another case) is ambiguous: Go would match it
// case-insensitively while the agent may not, so the gateway could check
// one ID and the agent serve another.
var a2aKeys = func() map[string][]string {
	out := map[string][]string{}
	for _, spellings := range [][]string{{"id"}, {"name"}, {"message"}, {"request"}, {"taskId", "task_id"}, {"contextId", "context_id"}, {"referenceTaskIds", "reference_task_ids"}} {
		out[a2aKeyFold(spellings[0])] = spellings
	}
	return out
}()

// a2aKeyFold is the name encoding/json would match a member by, with the
// underscore of the snake spelling dropped: Unicode simple folding, so
// "taſkId" (long s) folds like "taskId".
func a2aKeyFold(name string) string {
	return foldName(strings.ReplaceAll(name, "_", ""))
}

// exactMembers decodes an object's members by exact name and reports an
// ambiguous one: a repeated member, or a known name in another spelling.
func exactMembers(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &m) != nil || m == nil {
		return map[string]json.RawMessage{}, false
	}
	if repeatsMember(raw) {
		return m, true
	}
	for name := range m {
		spellings, known := a2aKeys[a2aKeyFold(name)]
		if !known {
			continue
		}
		ok := false
		for _, sp := range spellings {
			ok = ok || sp == name
		}
		if !ok {
			return m, true
		}
	}
	return m, false
}

// a2aStrings reads string or string-array members by exact name.
func a2aStrings(m map[string]json.RawMessage, names ...string) []string {
	out := []string{}
	for _, n := range names {
		var one string
		if json.Unmarshal(m[n], &one) == nil && one != "" {
			out = append(out, one)
			continue
		}
		var many []string
		if json.Unmarshal(m[n], &many) == nil {
			for _, v := range many {
				if v != "" {
					out = append(out, v)
				}
			}
		}
	}
	return out
}

func parseA2ACall(method string, params json.RawMessage) a2aCall {
	c := a2aCall{method: method, list: method == "ListTasks"}
	p, ambiguous := exactMembers(params)
	c.ambiguous = ambiguous
	switch {
	case a2aTaskMethods[method]:
		c.tasks = a2aStrings(p, "id")
		for _, n := range a2aStrings(p, "name") {
			c.tasks = append(c.tasks, strings.TrimPrefix(n, "tasks/"))
		}
	case a2aMessageMethods[method]:
		// Both shapes are read, so neither can hide an ID from the check.
		for _, field := range []string{"message", "request"} {
			m, amb := exactMembers(p[field])
			c.ambiguous = c.ambiguous || amb
			c.tasks = append(c.tasks, a2aStrings(m, "taskId", "task_id", "referenceTaskIds", "reference_task_ids")...)
			c.contexts = append(c.contexts, a2aStrings(m, "contextId", "context_id")...)
		}
	case c.list:
		c.contexts = a2aStrings(p, "contextId", "context_id")
	}
	return c
}

// a2aAnswerRefs collects the task and context IDs an agent's answer
// returns in protocol positions only: the result object and, for 1.0
// answers and stream events, its task, message, statusUpdate and
// artifactUpdate members. History, parts, artifacts and metadata are never
// read: a client can put any ID there and an agent may echo it.
func a2aAnswerRefs(result any, out map[store.A2ARef]bool) {
	root, ok := result.(map[string]any)
	if !ok {
		return
	}
	objects := []map[string]any{root}
	for _, member := range []string{"task", "message", "statusUpdate", "artifactUpdate"} {
		if m, ok := root[member].(map[string]any); ok {
			objects = append(objects, m)
		}
	}
	add := func(kind string, id any) {
		if s, ok := id.(string); ok && s != "" && len(s) <= a2aRefMaxBytes {
			out[store.A2ARef{Kind: kind, ID: s}] = true
		}
	}
	for _, x := range objects {
		add("context", x["contextId"])
		add("task", x["taskId"])
		if x["kind"] == "task" || x["status"] != nil && x["contextId"] != nil {
			add("task", x["id"])
		}
	}
}

func refList(set map[store.A2ARef]bool) []store.A2ARef {
	out := make([]store.A2ARef, 0, len(set))
	for r := range set {
		out = append(out, r)
	}
	return out
}

// a2aTaskNotFound is the answer for another team's task or context, the
// same as for an unknown one.
func a2aTaskNotFound(w http.ResponseWriter, id json.RawMessage) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	corekit.WriteManagedJSON(w, 404, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32001, "message": "Task not found"}})
}

// a2aOwnershipFailed answers a call whose task ownership could not be read
// or whose answer could not be filtered: it is never relayed unchecked.
func (s *Server) a2aOwnershipFailed(ctx context.Context, w http.ResponseWriter, id json.RawMessage, agent string, status int, err error) {
	s.log.ErrorContext(ctx, "a2a_task_ownership_failed", "agent", agent, "status", status, "error", err)
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	// gateway:problem-logged a2a_task_ownership_failed owns this server failure
	corekit.WriteManagedJSON(w, status, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32603, "message": "Agent task ownership unavailable"}})
}

// a2aAdmit checks a call before it reaches the agent. ok false means the
// call was answered.
func (s *Server) a2aAdmit(ctx context.Context, w http.ResponseWriter, r *http.Request, k *config.Key, a *config.Agent, id json.RawMessage, call a2aCall) bool {
	if s.store == nil || !corekit.OrganizationAdminsEnabled(s.current(r)) {
		return true
	}
	if call.ambiguous {
		jsonRPCError(w, id, -32600, "Invalid Request: params name an ID ambiguously (a repeated member or another spelling)")
		return false
	}
	if len(call.tasks) == 0 && len(call.contexts) == 0 {
		return true
	}
	refs := []store.A2ARef{}
	for _, t := range call.tasks {
		refs = append(refs, store.A2ARef{Kind: "task", ID: t})
	}
	for _, c := range call.contexts {
		refs = append(refs, store.A2ARef{Kind: "context", ID: c})
	}
	bctx, cancel := s.admissionStepContext(ctx, "a2a_owners", 3*time.Second)
	defer cancel()
	owners, err := s.store.A2AOwners(bctx, a.ID, refs)
	if err != nil {
		s.a2aOwnershipFailed(ctx, w, id, a.ID, 503, err)
		return false
	}
	claim := []store.A2ARef{}
	for _, ref := range refs {
		owner, bound := owners[ref]
		// A task is created by the agent: one never bound was never handed
		// to this team. A context a client names first becomes its own,
		// except as a ListTasks filter.
		if bound && owner != k.Team || !bound && (ref.Kind == "task" || call.list) {
			a2aTaskNotFound(w, id)
			return false
		}
		if !bound {
			claim = append(claim, ref)
		}
	}
	if len(claim) == 0 {
		return true
	}
	if err := s.store.BindA2A(bctx, a.ID, k.Team, k.ID, claim); err != nil {
		s.a2aOwnershipFailed(ctx, w, id, a.ID, 503, err)
		return false
	}
	// A concurrent first claim by another team wins: check again.
	owners, err = s.store.A2AOwners(bctx, a.ID, claim)
	if err != nil {
		s.a2aOwnershipFailed(ctx, w, id, a.ID, 503, err)
		return false
	}
	for _, ref := range claim {
		if owners[ref] != k.Team {
			a2aTaskNotFound(w, id)
			return false
		}
	}
	return true
}

// a2aBind binds the IDs of an answer to the caller's team. A failure is
// logged: a task left unbound answers 404 in multi-tenant mode; a context
// left unbound can be claimed by the first team that names it, which needs
// its ID.
func (s *Server) a2aBind(ctx context.Context, k *config.Key, a *config.Agent, refs []store.A2ARef) {
	if s.store == nil || k.Team == "" || len(refs) == 0 {
		return
	}
	bctx, cancel := s.admissionStepContext(context.WithoutCancel(ctx), "a2a_bind", 3*time.Second)
	defer cancel()
	if err := s.store.BindA2A(bctx, a.ID, k.Team, k.ID, refs); err != nil {
		s.log.WarnContext(ctx, "a2a_binding_failed", "agent", a.ID, "error", err)
	}
}

// a2aJSONAnswer handles a finite answer: it binds the IDs of an answer to
// a message and, for ListTasks in multi-tenant mode, keeps only the
// caller's tasks. ok false means the answer cannot be filtered and must
// not be relayed.
func (s *Server) a2aJSONAnswer(ctx context.Context, r *http.Request, k *config.Key, a *config.Agent, call a2aCall, body []byte) ([]byte, bool) {
	filter := call.list && s.store != nil && corekit.OrganizationAdminsEnabled(s.current(r))
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil {
		return body, !filter
	}
	if a2aMessageMethods[call.method] {
		set := map[store.A2ARef]bool{}
		a2aAnswerRefs(doc["result"], set)
		s.a2aBind(ctx, k, a, refList(set))
		return body, true
	}
	if !filter {
		return body, true
	}
	result, isObject := doc["result"].(map[string]any)
	if !isObject {
		// An error answer carries no tasks; anything else is refused.
		_, isError := doc["error"]
		return body, isError && doc["result"] == nil
	}
	tasks, _ := result["tasks"].([]any)
	refs := []store.A2ARef{}
	for _, t := range tasks {
		if m, ok := t.(map[string]any); ok {
			if id, ok := m["id"].(string); ok {
				refs = append(refs, store.A2ARef{Kind: "task", ID: id})
			}
		}
	}
	bctx, cancel := s.admissionStepContext(ctx, "a2a_owners", 3*time.Second)
	defer cancel()
	owners, err := s.store.A2AOwners(bctx, a.ID, refs)
	if err != nil {
		return body, false
	}
	kept := []any{}
	for _, t := range tasks {
		if m, ok := t.(map[string]any); ok {
			if id, ok := m["id"].(string); ok && owners[store.A2ARef{Kind: "task", ID: id}] == k.Team {
				kept = append(kept, t)
			}
		}
	}
	// The agent's total counts every caller's tasks: it leaves.
	result["tasks"] = kept
	delete(result, "totalSize")
	out, err := json.Marshal(doc)
	return out, err == nil
}

// a2aStreamBinder holds each SSE event until its blank line, binds the IDs
// it returns, then releases it, so a follow-up call never races its
// binding. IDs already bound in this stream are not written again.
type a2aStreamBinder struct {
	s     *Server
	ctx   context.Context
	k     *config.Key
	a     *config.Agent
	src   *bufio.Reader
	event bytes.Buffer
	data  bytes.Buffer
	out   bytes.Buffer
	seen  map[store.A2ARef]bool
	big   bool
}

func (b *a2aStreamBinder) flushEvent() {
	if b.data.Len() > 0 && !b.big {
		var doc map[string]any
		if json.Unmarshal(b.data.Bytes(), &doc) == nil {
			set := map[store.A2ARef]bool{}
			a2aAnswerRefs(doc["result"], set)
			fresh := []store.A2ARef{}
			for ref := range set {
				if !b.seen[ref] {
					b.seen[ref] = true
					fresh = append(fresh, ref)
				}
			}
			b.s.a2aBind(b.ctx, b.k, b.a, fresh)
		}
	}
	b.out.Write(b.event.Bytes())
	b.event.Reset()
	b.data.Reset()
	b.big = false
}

func (b *a2aStreamBinder) Read(p []byte) (int, error) {
	if b.seen == nil {
		b.seen = map[store.A2ARef]bool{}
	}
	for b.out.Len() == 0 {
		// ReadSlice bounds a line by the reader's buffer; a longer line, or
		// an event over a2aEventMaxBytes, is relayed as it comes without
		// binding: its IDs stay unbound, which only refuses later calls.
		line, err := b.src.ReadSlice('\n')
		// A line longer than the reader's buffer is gathered up to the
		// event bound, so a whole task on one data line is still bound.
		var long []byte
		for err == bufio.ErrBufferFull && len(long)+len(line) <= a2aEventMaxBytes {
			long = append(long, line...)
			line, err = b.src.ReadSlice('\n')
		}
		if long != nil {
			line = append(long, line...)
		}
		full := err == bufio.ErrBufferFull
		if full {
			err = nil
		}
		if len(line) > 0 {
			b.event.Write(line)
			trimmed := bytes.TrimRight(line, "\r\n")
			switch {
			case full:
				b.big = true
			case len(trimmed) == 0:
				b.flushEvent()
			case bytes.HasPrefix(trimmed, []byte("data:")) && !b.big:
				if b.data.Len() > 0 {
					b.data.WriteByte('\n')
				}
				b.data.Write(bytes.TrimPrefix(bytes.TrimPrefix(trimmed, []byte("data:")), []byte(" ")))
			}
			if b.big || b.event.Len() > a2aEventMaxBytes {
				b.big = true
				b.out.Write(b.event.Bytes())
				b.event.Reset()
				b.data.Reset()
			}
		}
		if err != nil {
			b.flushEvent()
			if b.out.Len() > 0 {
				break
			}
			return 0, err
		}
	}
	return b.out.Read(p)
}

// runA2ABindingRetention removes bindings unused for the retention days.
func (s *Server) runA2ABindingRetention(ctx context.Context) {
	if s.store == nil || !s.config.Load().Features["a2a_agents"] {
		return
	}
	bounded, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
	defer cancel()
	n, err := s.store.PurgeA2ABindings(bounded, 1000, store.A2ABindingRetentionDays)
	if err != nil {
		if ctx.Err() == nil {
			s.log.ErrorContext(ctx, "a2a_binding_retention_failed", "error", err)
		}
		return
	}
	if n > 0 {
		s.log.InfoContext(ctx, "a2a_binding_retention", "deleted", n)
	}
}
