// Package externalauthz is the Enterprise external_authorization feature,
// under the m7gtw Enterprise License. The core reaches it only through
// internal/eehooks; a build without this package leaves the feature off.
//
// For every request the gateway admitted and counted, it asks one decision
// of an HTTP service the operator runs, in the shape of the Open Policy
// Agent Data API: POST {"input": {...}} and read {"result": ...}. The input
// is typed and holds no content. The answer can only refuse: an allow adds
// nothing to what the gateway's own policies already decided.
package externalauthz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
)

// maxDecisionBytes bounds the answer read: a decision is one boolean, or
// an object with one, and nothing else in it is used.
const maxDecisionBytes = 64 << 10

// flag is the feature flag that turns the module on; its edition is
// "enterprise" in internal/config/feature_editions.go.
const flag = "external_authorization"

func init() {
	eehooks.ExternalAuthorization = &eehooks.ExternalAuthorizationHooks{
		Enabled: func(c *config.Config) bool { return c.Features[flag] },
		Authorize: func(ctx context.Context, client *http.Client, c *config.Config, in eehooks.ExternalAuthorizationInput) (bool, error) {
			return authorize(ctx, client, c.ExternalAuthorization, in)
		},
	}
}

// The classes of a service that gave no decision. They are fixed words: no
// text the service sent reaches a log or a client.
var (
	errUnreachable = errors.New("the external authorization service did not answer in time or could not be reached")
	errNotJSON     = errors.New("the external authorization service did not answer with a JSON object")
)

type statusError int

func (e statusError) Error() string {
	return "the external authorization service answered status " + strconv.Itoa(int(e))
}

// authorize makes the one decision call. It fails closed in two ways: a
// service that gives no decision is an error, and a decision that is not an
// explicit true is a refusal (also an undefined rule, which Open Policy
// Agent answers as an object without a result).
func authorize(ctx context.Context, client *http.Client, policy config.ExternalAuthorization, in eehooks.ExternalAuthorizationInput) (bool, error) {
	if in.Tags == nil {
		in.Tags = map[string]string{}
	}
	body, err := json.Marshal(struct {
		Input eehooks.ExternalAuthorizationInput `json:"input"`
	}{in})
	if err != nil {
		return false, errUnreachable
	}
	ctx, cancel := context.WithTimeout(ctx, policy.TimeoutDuration())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, policy.Endpoint, bytes.NewReader(body))
	if err != nil {
		return false, errUnreachable
	}
	req.Header.Set("Content-Type", "application/json")
	corekit.PropagateTrace(ctx, req)
	if token := config.Secret(policy.BearerTokenEnv); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	// A redirect would send the input, and the bearer, somewhere the
	// operator did not name.
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := direct.Do(req)
	if err != nil {
		return false, errUnreachable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, statusError(resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDecisionBytes+1))
	if err != nil {
		return false, errUnreachable
	}
	if len(raw) > maxDecisionBytes {
		return false, errNotJSON
	}
	var answer map[string]json.RawMessage
	if json.Unmarshal(raw, &answer) != nil {
		return false, errNotJSON
	}
	return allows(answer["result"]), nil
}

// allows reads a decision: the boolean true, or an object whose allow
// member is the boolean true. Everything else refuses: false, null, a
// missing result, a string "true", a number, a list.
func allows(result json.RawMessage) bool {
	var direct bool
	if json.Unmarshal(result, &direct) == nil {
		return direct
	}
	// A map, so the member is read under its exact name: a struct field
	// would also take "Allow" or "ALLOW".
	var object map[string]json.RawMessage
	if json.Unmarshal(result, &object) != nil {
		return false
	}
	return string(bytes.TrimSpace(object["allow"])) == "true"
}
