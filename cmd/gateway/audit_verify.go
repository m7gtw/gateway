package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// auditVerifyExitTampered is the status of `gateway audit-verify` when the
// chain does not verify: distinct from 0 (verified or not started), 1 (could
// not tell) and 2 (usage), so a scheduled job can alert on it.
const auditVerifyExitTampered = 3

var auditExpectPair = lazyregexp.New(`^(0|[1-9][0-9]{0,18}):([a-f0-9]{64})$`)

// parseAuditExpect reads the optional `--expect <seq>:<sha256 hex>` (a pair
// kept outside the database, such as the head of an audit_chain_sealed log
// line, checked against the recomputed chain) and `--expect-anchor
// <seq>:<sha256 hex>` (the newest logged audit_chain_checkpoint pair, which
// the current anchor must equal), each at most once, in any order.
func parseAuditExpect(args []string) (expect, anchor *store.AuditChainExpect, ok bool) {
	for len(args) > 0 {
		if len(args) < 2 {
			return nil, nil, false
		}
		m := auditExpectPair.FindStringSubmatch(args[1])
		if m == nil {
			return nil, nil, false
		}
		seq, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return nil, nil, false
		}
		pair := &store.AuditChainExpect{Seq: seq, Hash: m[2]}
		switch {
		case args[0] == "--expect" && expect == nil:
			expect = pair
		case args[0] == "--expect-anchor" && anchor == nil:
			anchor = pair
		default:
			return nil, nil, false
		}
		args = args[2:]
	}
	return expect, anchor, true
}

// auditVerify recomputes the audit hash chain and prints the report as
// one JSON object. It reads only: it never migrates (a schema behind this
// binary is refused), never seals and records nothing in the database, so it
// can run against a replica or a restored backup. It works whatever the
// audit_tamper_evidence flag says, and has no HTTP deadline or statement
// timeout (one hour at most), so it suits a chain too long for the console's
// 60 s verification.
func auditVerify(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	expect, anchor, ok := parseAuditExpect(args)
	if !ok {
		fmt.Fprint(stderr, usage)
		return 2
	}
	c, err := loadStartupConfig(getenv)
	if err != nil {
		if diagnosis := config.SecretManagerDiagnosis(); diagnosis != "" {
			err = fmt.Errorf("%w; %s", err, diagnosis)
		}
		fmt.Fprintf(stderr, "invalid configuration: %v\n", err)
		return 1
	}
	databaseURL := config.Secret(c.Storage.DatabaseURLEnv)
	if databaseURL == "" {
		fmt.Fprintf(stderr, "audit verification failed: %v\n", c.Storage.DatabaseRequired())
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	database, err := store.OpenVerifiedSchema(ctx, databaseURL, c.Storage)
	if err != nil {
		fmt.Fprintf(stderr, "audit verification failed: %v\n", err)
		return 1
	}
	defer database.Close()
	report, err := database.VerifyAuditChain(ctx, store.AuditChainVerifyOptions{Expect: expect, ExpectAnchor: anchor})
	if err != nil {
		fmt.Fprintf(stderr, "audit verification failed: %v\n", err)
		return 1
	}
	var out any = report
	tampered := report.Status == "tampered"
	// The MCP execution chain is verified with the audit chain
	// whenever it exists, whether its flag is set in YAML or in PostgreSQL.
	mcp, err := database.VerifyMCPExecutionChain(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "audit verification failed: %v\n", err)
		return 1
	}
	if c.Features["mcp_execution_chain"] || mcp.Status != "not_started" {
		tampered = tampered || mcp.Status == "tampered"
		out = struct {
			store.AuditChainReport
			MCPExecutions store.MCPChainReport `json:"mcp_executions"`
		}{report, mcp}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return 1
	}
	if _, err = fmt.Fprintln(stdout, string(raw)); err != nil {
		return 1
	}
	if tampered {
		return auditVerifyExitTampered
	}
	return 0
}
