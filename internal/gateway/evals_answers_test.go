package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"

	"github.com/m7gtw/gateway/internal/evaltypes"
)

// The answers of the evaluation API as a client decodes them: the fields
// the end-to-end tests of this package read, under the names the API
// documents. The evaluation module (ee/evals) owns the full shapes; these
// tests reach it only through the linked routes.

type evalPageMeta struct {
	Page       int `json:"page"`
	Limit      int `json:"limit"`
	TotalItems int `json:"total_items"`
	TotalPages int `json:"total_pages"`
}

type publicRun struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DatasetName string `json:"dataset_name"`
	Origin      string `json:"origin"`
	Status      string `json:"status"`
	Total       int    `json:"total"`
	Done        int    `json:"done"`
	Failed      int    `json:"failed"`
}

type publicRunItem struct {
	RunID        string            `json:"run_id"`
	ItemID       string            `json:"item_id"`
	ScoreTarget  string            `json:"score_target"`
	Status       string            `json:"status"`
	Input        json.RawMessage   `json:"input"`
	Output       string            `json:"output"`
	Error        string            `json:"error"`
	LatencyMS    int64             `json:"latency_ms"`
	InputTokens  int64             `json:"input_tokens"`
	OutputTokens int64             `json:"output_tokens"`
	Scores       []json.RawMessage `json:"scores"`
}

type scoreTally struct {
	Improved  int `json:"improved"`
	Regressed int `json:"regressed"`
	Unchanged int `json:"unchanged"`
	Changed   int `json:"changed"`
	Missing   int `json:"missing,omitempty"`
}

type runScoreAggregate struct {
	DataType string   `json:"data_type"`
	Count    int      `json:"count"`
	Avg      *float64 `json:"avg,omitempty"`
}

type comparedRun struct {
	ID        string                 `json:"id"`
	Origin    string                 `json:"origin"`
	Completed int                    `json:"completed"`
	VsBase    map[string]*scoreTally `json:"vs_baseline,omitempty"`
}

type comparedItem struct {
	ItemID      string `json:"item_id"`
	ItemDiffers bool   `json:"item_differs"`
	Regressed   bool   `json:"regressed"`
	Runs        map[string]struct {
		Output string              `json:"output,omitempty"`
		Delta  map[string]*float64 `json:"delta,omitempty"`
	} `json:"runs"`
}

type comparisonCharts struct {
	Scores map[string]struct {
		Bins []struct {
			Counts map[string]int `json:"counts"`
		} `json:"bins"`
	} `json:"scores"`
	Latency *json.RawMessage `json:"latency,omitempty"`
}

type evaluatorTemplate struct {
	ID     string                    `json:"id"`
	Output evaltypes.EvaluatorOutput `json:"output"`
}

type runEvaluationEstimate struct {
	Items        int     `json:"items"`
	JudgeCalls   int     `json:"judge_calls"`
	EstimatedUSD *string `json:"estimated_usd,omitempty"`
	State        string  `json:"state"`
}

type trialStat struct {
	Mean     *float64 `json:"mean,omitempty"`
	StdDev   *float64 `json:"stddev,omitempty"`
	Passed   int      `json:"passed"`
	Assessed int      `json:"assessed"`
	PassAtK  *bool    `json:"pass_at_k,omitempty"`
	PassAllK *bool    `json:"pass_all_k,omitempty"`
}

// remoteItem and remoteOutput are what a remote experiment's endpoint
// receives and answers.
type remoteItem struct {
	ItemID string          `json:"item_id"`
	Input  json.RawMessage `json:"input"`
}

type remoteOutput struct {
	ItemID string `json:"item_id"`
	Output string `json:"output"`
	Error  string `json:"error,omitempty"`
}

// The identifiers an evaluator's run writes, as they are stored: a
// result's ID is the same for the same evaluator and target, so a run
// repeated writes its result once; the judge's request and the key that
// pays for it name the evaluator.

func evaluatorResultID(evaluatorID, scope, target string) string {
	sum := sha256.Sum256([]byte(evaluatorID + "\x00" + scope + "\x00" + target))
	return "evr_" + hex.EncodeToString(sum[:12])
}

func evaluatorRequestID(evaluatorID string, version int64, scope, target string) string {
	sum := sha256.Sum256([]byte(scope + "\x00" + target))
	return "evaluator." + evaluatorID + ".v" + strconv.FormatInt(version, 10) + "." + hex.EncodeToString(sum[:8])
}

func evaluatorPrincipal(id string) string { return "eval:evaluator:" + id }

// evaluatorJobMaxAttempts is how many judge attempts a live run gets.
const evaluatorJobMaxAttempts = 3
