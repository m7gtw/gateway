package gateway

// The gateway's tests run with the Enterprise packages linked in, as the
// gateway binary does (cmd/gateway).
import (
	"context"

	_ "github.com/m7gtw/gateway/ee/adaptiverouting"
	_ "github.com/m7gtw/gateway/ee/agentevals"
	_ "github.com/m7gtw/gateway/ee/agentsimulation"
	_ "github.com/m7gtw/gateway/ee/aliasevaluators"
	_ "github.com/m7gtw/gateway/ee/artifacts"
	_ "github.com/m7gtw/gateway/ee/attribution"
	_ "github.com/m7gtw/gateway/ee/auditchain"
	_ "github.com/m7gtw/gateway/ee/auditexplorer"
	_ "github.com/m7gtw/gateway/ee/auditretention"
	_ "github.com/m7gtw/gateway/ee/cachesharing"
	_ "github.com/m7gtw/gateway/ee/contentredaction"
	_ "github.com/m7gtw/gateway/ee/customroles"
	_ "github.com/m7gtw/gateway/ee/evalcomments"
	_ "github.com/m7gtw/gateway/ee/evals"
	_ "github.com/m7gtw/gateway/ee/evaluationmetrics"
	_ "github.com/m7gtw/gateway/ee/externalauthz"
	_ "github.com/m7gtw/gateway/ee/guardrailpolicies"
	_ "github.com/m7gtw/gateway/ee/keyrotation"
	_ "github.com/m7gtw/gateway/ee/latencymonitors"
	_ "github.com/m7gtw/gateway/ee/mcpaudit"
	_ "github.com/m7gtw/gateway/ee/organizations"
	_ "github.com/m7gtw/gateway/ee/orgmodelaliases"
	_ "github.com/m7gtw/gateway/ee/promptcompression"
	_ "github.com/m7gtw/gateway/ee/promptdelegations"
	_ "github.com/m7gtw/gateway/ee/promptlabels"
	_ "github.com/m7gtw/gateway/ee/promptscoped"
	_ "github.com/m7gtw/gateway/ee/regressionsuites"
	_ "github.com/m7gtw/gateway/ee/requestreplay"
	_ "github.com/m7gtw/gateway/ee/reviewcalibration"
	_ "github.com/m7gtw/gateway/ee/routeexperiments"
	_ "github.com/m7gtw/gateway/ee/scim"
	_ "github.com/m7gtw/gateway/ee/secretmanager"
	_ "github.com/m7gtw/gateway/ee/sso"
	_ "github.com/m7gtw/gateway/ee/teamconsole"
	_ "github.com/m7gtw/gateway/ee/topicsapi"
	"github.com/m7gtw/gateway/internal/eehooks"
)

// runEnterpriseJobs runs the Enterprise background jobs the retention
// worker runs (the audit and MCP execution chain seals, audit retention).
func (s *Server) runEnterpriseJobs(ctx context.Context) {
	for _, job := range eehooks.BackgroundJobs {
		job(ctx, serverHost{s})
	}
}
