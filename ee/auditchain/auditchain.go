// Package auditchain is the Enterprise tamper evidence of the audit log
// and of MCP executions (audit_tamper_evidence, mcp_execution_chain), under
// the m7gtw Enterprise License.
package auditchain

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/eehooks"
)

var auditChainHash = lazyregexp.New(`^[a-f0-9]{64}$`)

// Audit tamper evidence: the sealer runs in the retention worker, and
// global administrators read the chain state or run a full verification.

const (
	auditChainSealBatch = 1000
	// auditChainSealBudget is how long one tick keeps sealing batches; the
	// rest of a large backlog waits for the next tick. It is a schedule,
	// not a database bound: each batch is one background step.
	auditChainSealBudget = 20 * time.Second
	// auditChainSealStep is one batch's own budget; storage.database.
	// background_timeout applies when larger.
	auditChainSealStep = 10 * time.Second
)

type module struct{ h eehooks.Host }

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.AdminRoute {
		return eehooks.AdminRoute{Pattern: pattern, Handler: func(h eehooks.Host) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.AdminRoutes = append(eehooks.AdminRoutes,
		route("GET /api/admin/audit-chain", func(m *module) http.HandlerFunc { return m.getAuditChain }),
		route("POST /api/admin/audit-chain/verify", func(m *module) http.HandlerFunc { return m.verifyAuditChain }),
	)
	eehooks.BackgroundJobs = append(eehooks.BackgroundJobs,
		func(ctx context.Context, h eehooks.Host) { (&module{h: h}).runAuditChainSeal(ctx) },
		func(ctx context.Context, h eehooks.Host) { (&module{h: h}).runMCPExecutionChainSeal(ctx) },
	)
}

func (m *module) getAuditChain(w http.ResponseWriter, r *http.Request) {
	if !m.h.Governance(w, r, false, "audit_tamper_evidence", "Audit tamper evidence") {
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	v, err := m.h.Store().AuditChainStatus(ctx)
	if err != nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Audit chain storage temporarily unavailable", err)
		return
	}
	m.h.JSON(w, 200, v)
}

// verifyAuditChain recomputes the whole chain after the anchor. It reads one
// snapshot and is bounded by the request deadline; a chain too long for it
// is verified with `gateway audit-verify`, which has no HTTP deadline.
func (m *module) verifyAuditChain(w http.ResponseWriter, r *http.Request) {
	if !m.h.Governance(w, r, true, "audit_tamper_evidence", "Audit tamper evidence") {
		return
	}
	// An optional body checks one externally kept pair, for example the head
	// of an audit_chain_sealed log line: {"expect": {"seq": 42, "hash": "…"}}.
	var in struct {
		Expect       *store.AuditChainExpect `json:"expect"`
		ExpectAnchor *store.AuditChainExpect `json:"expect_anchor"`
	}
	if r.ContentLength != 0 && !m.h.DecodeJSON(w, r, &in) {
		return
	}
	for _, e := range []*store.AuditChainExpect{in.Expect, in.ExpectAnchor} {
		if e != nil && (e.Seq < 0 || !auditChainHash.MatchString(e.Hash) || e.Result != "") {
			m.h.Problem(w, 400, "invalid_expect", "expect and expect_anchor need a nonnegative seq and a 64-character lowercase hex hash")
			return
		}
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 60*time.Second)
	defer cancel()
	report, err := m.h.Store().VerifyAuditChain(ctx, store.AuditChainVerifyOptions{Record: true, RequestID: m.h.RequestID(r), Expect: in.Expect, ExpectAnchor: in.ExpectAnchor})
	if err != nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Audit chain verification did not complete; retry, or run gateway audit-verify for a long chain", err)
		return
	}
	if report.Status == "tampered" {
		m.h.Log().ErrorContext(r.Context(), "audit_chain_tampered", "request_id", m.h.RequestID(r), "kind", report.Failure.Kind, "seq", report.Failure.Seq, "head_seq", report.HeadSeq, "head_hash", report.HeadHash)
	}
	// The MCP execution chain is verified with the audit chain, and
	// once it exists it is verified even with its flag off.
	mcp, err := m.h.Store().VerifyMCPExecutionChain(ctx)
	if err != nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "MCP execution chain verification did not complete; retry, or run gateway audit-verify", err)
		return
	}
	if !m.h.Config(r).Features["mcp_execution_chain"] && mcp.Status == "not_started" {
		m.h.JSON(w, 200, report)
		return
	}
	if mcp.Status == "tampered" {
		m.h.Log().ErrorContext(r.Context(), "mcp_execution_chain_tampered", "request_id", m.h.RequestID(r), "kind", mcp.Failure.Kind, "seq", mcp.Failure.Seq, "head_seq", mcp.HeadSeq, "head_hash", mcp.HeadHash)
	}
	m.h.JSON(w, 200, struct {
		store.AuditChainReport
		MCPExecutions store.MCPChainReport `json:"mcp_executions"`
	}{report, mcp})
}

// runAuditChainSeal seals the committed backlog in bounded batches. Each seal
// logs the new head: that log line, kept outside the database, is the copy
// an operator compares with a later verification.
func (m *module) runAuditChainSeal(ctx context.Context) {
	c := m.h.Running()
	if !c.Features["audit_tamper_evidence"] || m.h.Store() == nil {
		return
	}
	stop := time.Now().Add(auditChainSealBudget)
	requestID := "audit-chain-" + randomHex(16)
	sealed := 0
	var last store.AuditChainSeal
	for ctx.Err() == nil && time.Now().Before(stop) {
		step, cancel := m.h.BackgroundStoreContext(ctx, auditChainSealStep)
		run, err := m.h.Store().SealAuditChain(step, auditChainSealBatch, requestID)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				m.h.Log().ErrorContext(ctx, "audit_chain_seal_failed", "request_id", requestID, "error", err)
			}
			break
		}
		if run.Started {
			m.h.Log().InfoContext(ctx, "audit_chain_started", "request_id", requestID)
		}
		if run.Skipped != "" || run.Sealed == 0 {
			break
		}
		sealed += run.Sealed
		last = run
		if run.Sealed < auditChainSealBatch {
			break
		}
	}
	if sealed > 0 {
		m.h.Log().InfoContext(ctx, "audit_chain_sealed", "request_id", requestID, "sealed", sealed, "head_seq", last.HeadSeq, "head_hash", last.Head)
	}
}

// runMCPExecutionChainSeal seals closed MCP execution records
// (mcp_execution_chain) in bounded batches and logs each new head, the copy
// kept outside the database.
func (m *module) runMCPExecutionChainSeal(ctx context.Context) {
	c := m.h.Running()
	if !c.Features["mcp_execution_chain"] || !c.Features["mcp_execution_audit"] || m.h.Store() == nil {
		return
	}
	stop := time.Now().Add(auditChainSealBudget)
	requestID := "mcp-chain-" + randomHex(16)
	sealed := 0
	var last store.AuditChainSeal
	for ctx.Err() == nil && time.Now().Before(stop) {
		step, cancel := m.h.BackgroundStoreContext(ctx, auditChainSealStep)
		run, err := m.h.Store().SealMCPExecutionChain(step, auditChainSealBatch, requestID)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				m.h.Log().ErrorContext(ctx, "mcp_execution_chain_seal_failed", "request_id", requestID, "error", err)
			}
			break
		}
		if run.Started {
			m.h.Log().InfoContext(ctx, "mcp_execution_chain_started", "request_id", requestID)
		}
		if run.Skipped != "" || run.Sealed == 0 {
			break
		}
		sealed += run.Sealed
		last = run
		if run.Sealed < auditChainSealBatch {
			break
		}
	}
	if sealed > 0 {
		m.h.Log().InfoContext(ctx, "mcp_execution_chain_sealed", "request_id", requestID, "sealed", sealed, "head_seq", last.HeadSeq, "head_hash", last.Head)
	}
}
