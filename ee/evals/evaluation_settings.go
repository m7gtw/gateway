package evals

import (
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
)

// evaluationSettings answers the effective `evaluation` block with where
// each value comes from: the evaluator runtime of evaluators (idle
// windows, worker concurrency, test-pane bounds), the label
// bounds of the evaluation series and the monitor scheduler's settings,
// and the monitors declared in YAML that the session may see.
// The block is YAML, read at startup: the endpoint is how the API and the
// console read it, they do not change it. It needs evaluators,
// evaluation_metrics or evaluation_monitors; the values are configuration
// (config:read), the YAML monitors are filtered by the session's monitor
// access.
func (s *module) evaluationSettings(w http.ResponseWriter, r *http.Request) {
	if !s.RequireSession(w, r, false) {
		return
	}
	c := s.Config(r)
	v2, metrics, monitors := evaltypes.EvaluatorsOn(c), evaltypes.EvaluationMetricsOn(c), evaltypes.MonitorsOn(c)
	remote := c.Features[remoteExperimentsFlag] && evaltypes.ExperimentTracesOn(c)
	if !v2 && !metrics && !monitors && !remote {
		s.Problem(w, 404, "feature_disabled", "Evaluators, evaluation metrics and evaluation monitors are disabled")
		return
	}
	source := func(set bool) string {
		if set {
			return "configuration"
		}
		return "default"
	}
	e := c.Evaluation
	m, mon := e.Metrics, e.Monitors
	code, codeSet := e.Code.Effective(), e.Code
	items := []config.Monitor{}
	if monitors && s.Store() != nil {
		session, _ := s.ReadSession(r)
		if read, err := s.MonitorReadVisibility(r.Context(), c, session); err == nil {
			for _, item := range mon.Items {
				if read.Allows(item.TeamID) {
					item.Source = "yaml"
					items = append(items, item)
				}
			}
		}
	}
	// The evaluators declared in YAML that the session may read:
	// those the evaluator list itself answers for it.
	declared := []config.EvaluatorDeclaration{}
	if v2 && s.Store() != nil && len(e.Evaluators) > 0 {
		session, _ := s.ReadSession(r)
		all, teams := session.Role == "admin" || session.Role == "viewer", s.ReaderScope(session)
		if list, err := s.Store().ListEvaluators(r.Context(), all, teams); err == nil {
			visible := map[string]bool{}
			for _, ev := range list {
				visible[ev.ID] = true
			}
			for _, d := range e.Evaluators {
				if visible[d.ID] {
					declared = append(declared, d)
				}
			}
		}
	}
	// The names are the configuration file's own, so that the file, the
	// API and the console say one thing; the evaluator durations are also
	// answered in seconds.
	corekit.WriteManagedJSON(w, 200, map[string]any{
		"evaluation": map[string]any{
			"trace_idle":         e.TraceIdleWindow().String(),
			"session_idle":       e.SessionIdleWindow().String(),
			"span_delay":         e.SpanDelayWindow().String(),
			"worker_concurrency": e.Concurrency(),
			"test_max_targets":   e.TestTargets(),
			"max_variable_bytes": e.VariableBytes(),
			"job_retention_days": int(e.JobRetention() / (24 * time.Hour)),
			// On-demand runs and code limits.
			"max_run_targets": e.RunTargets(),
			"evaluators":      declared,
			"code": map[string]int{"timeout_ms": code.TimeoutMS, "memory_pages": code.MemoryPages, "heap_bytes": code.HeapBytes, "max_program_bytes": code.MaxProgramBytes,
				"max_input_bytes": code.MaxInputBytes, "max_result_bytes": code.MaxResultBytes, "team_concurrency": code.TeamConcurrency},
			"metrics":            map[string]any{"max_evaluations": m.Evaluations(), "max_value_labels": m.ValueLabels(), "team_label": m.TeamLabel, "max_teams": m.Teams()},
			"remote_experiments": remoteSettings(e.RemoteExperiments),
			"monitors":           map[string]any{"tick": corekit.ShortDuration(mon.AppliedTick()), "max_per_team": mon.PerTeam(), "backtest_days": int(mon.Backtest() / (24 * time.Hour)), "console_url": mon.ConsoleURL, "items": items},
		},
		"seconds": map[string]int{
			"trace_idle":   int(e.TraceIdleWindow() / time.Second),
			"session_idle": int(e.SessionIdleWindow() / time.Second),
			"span_delay":   int(e.SpanDelayWindow() / time.Second),
		},
		"sources": map[string]string{
			"trace_idle":         source(e.TraceIdle != ""),
			"session_idle":       source(e.SessionIdle != ""),
			"span_delay":         source(e.SpanDelay != ""),
			"worker_concurrency": source(e.WorkerConcurrency != 0),
			"test_max_targets":   source(e.TestMaxTargets != 0),
			"max_variable_bytes": source(e.MaxVariableBytes != 0),
			"job_retention_days": source(e.JobRetentionDays != 0),
			"max_run_targets":    source(e.MaxRunTargets != 0),
			"code.timeout_ms":    source(codeSet.TimeoutMS != 0), "code.memory_pages": source(codeSet.MemoryPages != 0), "code.heap_bytes": source(codeSet.HeapBytes != 0),
			"code.max_program_bytes": source(codeSet.MaxProgramBytes != 0), "code.max_input_bytes": source(codeSet.MaxInputBytes != 0), "code.max_result_bytes": source(codeSet.MaxResultBytes != 0),
			"code.team_concurrency": source(codeSet.TeamConcurrency != 0),
			"max_evaluations":       source(m.MaxEvaluations != 0), "max_value_labels": source(m.MaxValueLabels != nil), "team_label": source(m.TeamLabel), "max_teams": source(m.MaxTeams != 0),
			"remote_experiments.timeout_ms": source(e.RemoteExperiments.TimeoutMS != 0), "remote_experiments.max_timeout_ms": source(e.RemoteExperiments.MaxTimeoutMS != 0),
			"remote_experiments.max_retries": source(e.RemoteExperiments.MaxRetries != 0), "remote_experiments.max_concurrency": source(e.RemoteExperiments.MaxConcurrency != 0),
			"remote_experiments.max_batch_items": source(e.RemoteExperiments.MaxBatchItems != 0), "remote_experiments.callback_wait": source(e.RemoteExperiments.CallbackWait != ""),
			"remote_experiments.allowed_private_cidrs": source(len(e.RemoteExperiments.AllowedPrivateCIDRs) > 0), "remote_experiments.allow_loopback_http": source(e.RemoteExperiments.AllowLoopbackHTTP),
			"tick": source(mon.Tick != ""), "max_per_team": source(mon.MaxPerTeam != 0), "backtest_days": source(mon.BacktestDays != 0), "console_url": source(mon.ConsoleURL != ""),
		},
		"features": map[string]bool{evaltypes.EvaluatorsFlag: v2, codeEvaluatorsFlag: codeEvaluatorsOn(c), evaltypes.EvaluationMetricsFlag: metrics, evaltypes.EvaluationMonitorsFlag: monitors, remoteExperimentsFlag: remote},
		"applies":  "restart",
	})
}

// remoteSettings is evaluation.remote_experiments with its defaults,
// under the configuration file's names.
func remoteSettings(r config.EvaluationRemoteConfig) map[string]any {
	e := r.Effective()
	cidrs := e.AllowedPrivateCIDRs
	if cidrs == nil {
		cidrs = []string{}
	}
	return map[string]any{"timeout_ms": e.TimeoutMS, "max_timeout_ms": e.MaxTimeoutMS, "max_retries": e.MaxRetries, "max_concurrency": e.MaxConcurrency, "max_batch_items": e.MaxBatchItems, "callback_wait": e.CallbackWait, "allowed_private_cidrs": cidrs, "allow_loopback_http": e.AllowLoopbackHTTP}
}
