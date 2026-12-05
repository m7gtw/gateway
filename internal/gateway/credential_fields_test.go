package gateway

import (
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/m7gtw/gateway/internal/config"
)

// scrubFields runs the scrubber over in with the given field names and no
// credential, whole and byte by byte, and fails if the two disagree.
func scrubFields(t *testing.T, names []string, in string) string {
	t.Helper()
	whole, _ := io.ReadAll(&credentialScrubber{src: io.NopCloser(strings.NewReader(in)), fields: fieldScrub{names: newNameMatcher(names)}})
	split, _ := io.ReadAll(&credentialScrubber{src: io.NopCloser(iotest.OneByteReader(strings.NewReader(in))), fields: fieldScrub{names: newNameMatcher(names)}})
	if string(whole) != string(split) {
		t.Fatalf("whole %q != byte-by-byte %q", whole, split)
	}
	return string(whole)
}

func defaultFieldNames() []string { return config.ProviderErrorPolicy{}.FieldNames() }

// The body of the reference's PR 54302 proof, with synthetic values: every
// credential-named string goes; plain fields, numbers and a name that holds a
// time and not a secret stay.
func TestProviderErrorCredentialNamedFields(t *testing.T) {
	in := `{"error":{"message":"synthetic upstream rejection","type":"invalid_request_error","param":"max_tokens","code":"synthetic_bad_request",` +
		`"api_key_used":"FAKE-CRED-0","password_max":"FAKE-CRED-1","secret_type":"FAKE-CRED-2","token_expires":"2026-12-01T00:00:00Z",` +
		`"subscription_key":"FAKE-CRED-4","license_key":"FAKE-CRED-5","connectionString":"FAKE-CRED-6","accountKey":"FAKE-CRED-7","sharedKey":"FAKE-CRED-8",` +
		`"token_count":3,"api_key":"FAKE-CONTROL","cache_key":"ck-1","key_id":"kid-1","token_type":"bearer","api_key_count":2,"client_secret":null,"password":{"len":3}}}`
	out := scrubFields(t, defaultFieldNames(), in)
	if strings.Contains(out, "FAKE-") {
		t.Fatalf("a credential-named value was relayed: %s", out)
	}
	var doc struct {
		Error map[string]any
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not JSON any more: %v %s", err, out)
	}
	e := doc.Error
	for _, k := range []string{"api_key_used", "password_max", "secret_type", "subscription_key", "license_key", "connectionString", "accountKey", "sharedKey", "api_key"} {
		if e[k] != credentialRedaction {
			t.Errorf("%s = %v", k, e[k])
		}
	}
	keep := map[string]any{"message": "synthetic upstream rejection", "type": "invalid_request_error", "param": "max_tokens", "code": "synthetic_bad_request",
		"token_expires": "2026-12-01T00:00:00Z", "token_count": 3.0, "cache_key": "ck-1", "key_id": "kid-1", "token_type": "bearer", "api_key_count": 2.0, "client_secret": nil}
	for k, want := range keep {
		if e[k] != want {
			t.Errorf("%s = %v, want %v", k, e[k], want)
		}
	}
	if m, ok := e["password"].(map[string]any); !ok || m["len"] != 3.0 {
		t.Errorf("an object under a credential name changed: %v", e["password"])
	}
}

func TestProviderErrorCredentialFieldShapes(t *testing.T) {
	names := defaultFieldNames()
	for name, tc := range map[string]struct{ in, want string }{
		"nested":                         {`{"error":{"details":[{"client_secret":"s3cr3t-value"}]}}`, `{"error":{"details":[{"client_secret":"[redacted]"}]}}`},
		"escaped key":                    {`{"api_key":"abc","Api-Key":"def"}`, `{"api_key":"[redacted]","Api-Key":"[redacted]"}`},
		"spaces in value":                {`{"connection_string": "Server=db; Password=pw x"}`, `{"connection_string": "[redacted]"}`},
		"escapes in value":               {`{"password":"a\"b\\céd"}`, `{"password":"[redacted]"}`},
		"whitespace":                     {"{\"secret\" :\n \"v\"}", "{\"secret\" :\n \"[redacted]\"}"},
		"value not a key":                {`{"note":"password","next":"x"}`, `{"note":"password","next":"x"}`},
		"key in an array":                {`["password","x"]`, `["password","x"]`},
		"empty value":                    {`{"password":""}`, `{"password":""}`},
		"json in a string":               {`{"error":{"message":"upstream: {\"password\": \"hunter2xyz\", \"n\": 1}"}}`, `{"error":{"message":"upstream: {\"password\": \"[redacted]\", \"n\": 1}"}}`},
		"event stream":                   {"event: error\ndata: {\"error\":{\"accountKey\":\"AAAA\"}}\n\n", "event: error\ndata: {\"error\":{\"accountKey\":\"[redacted]\"}}\n\n"},
		"unterminated value":             {`{"error":{"password":"abc def`, `{"error":{"password":"[redacted]`},
		"long key":                       {`{"` + strings.Repeat("a", 70) + `password":"x"}`, `{"` + strings.Repeat("a", 70) + `password":"[redacted]"}`},
		"pretty printed":                 {"{\n  \"password\":\n    \"x y\"\n}", "{\n  \"password\":\n    \"[redacted]\"\n}"},
		"string array":                   {`{"headers":{"Authorization":["Bearer abcdefSECRET"],"X-Api-Key":["K1", "K2"],"Accept":["json"]}}`, `{"headers":{"Authorization":["[redacted]"],"X-Api-Key":["[redacted]", "[redacted]"],"Accept":["json"]}}`},
		"array then text":                {`{"password":["a"],"note":"keep"}`, `{"password":["[redacted]"],"note":"keep"}`},
		"nested array":                   {`{"password":[["a"]]}`, `{"password":[["a"]]}`},
		"escaped quote one level down":   {`{"message":"upstream: {\"password\": \"ab\\\"cd SECRET\"}"}`, `{"message":"upstream: {\"password\": \"[redacted]\"}"}`},
		"reflected quote one level down": {`{"message":"Invalid model 'x\"' upstream: {\"password\": \"SECRET\"}"}`, `{"message":"Invalid model 'x\"' upstream: {\"password\": \"[redacted]\"}"}`},
		"stray quote in text":            {"Error 5\" screen. Body: {\"password\": \"SECRET\"}", "Error 5\" screen. Body: {\"password\": \"[redacted]\"}"},
		"line break ends a value":        {"data: {\"password\":\"abc\ndata: {\"ok\":\"yes\"}\n", "data: {\"password\":\"[redacted]\ndata: {\"ok\":\"yes\"}\n"},
		"more default names":             {`{"auth_token":"S","api_token":"S2","SecurityToken":"S3","Cookie":"session=S4"}`, `{"auth_token":"[redacted]","api_token":"[redacted]","SecurityToken":"[redacted]","Cookie":"[redacted]"}`},
	} {
		t.Run(name, func(t *testing.T) {
			if got := scrubFields(t, names, tc.in); got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestProviderErrorSignedURLs(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"azure sas":         {`{"error":{"message":"blob https://a.blob.core.windows.net/c/f?sv=2024-01-01&se=2026-12-01&sp=r&sig=AbC%2Bdef%3D more"}}`, `{"error":{"message":"blob https://a.blob.core.windows.net/c/f?sv=2024-01-01&se=2026-12-01&sp=r&sig=[redacted] more"}}`},
		"sig first":         {`url?sig=Zm9v%2F&sp=r`, `url?sig=[redacted]&sp=r`},
		"aws presigned":     {`u?X-Amz-Credential=AKIAEXAMPLE%2F2026&X-Amz-Signature=abcdef0123`, `u?X-Amz-Credential=[redacted]&X-Amz-Signature=[redacted]`},
		"escaped amp":       {`"u?sig=abc&sp=r"`, `"u?sig=[redacted]&sp=r"`},
		"not a param":       {`the sig=abc in prose`, `the sig=abc in prose`},
		"html entity":       {`<a href="u?sv=1&amp;sig=SECRET">`, `<a href="u?sv=1&amp;sig=[redacted]">`},
		"access token":      {`u?access_token=SECRET&x=1`, `u?access_token=[redacted]&x=1`},
		"connection string": {`DefaultEndpointsProtocol=https;AccountName=a;AccountKey=SECRET==;EndpointSuffix=core`, `DefaultEndpointsProtocol=https;AccountName=a;AccountKey=[redacted];EndpointSuffix=core`},
		// A name that only contains a credential name goes too (over-redaction).
		"shared access key": {`Endpoint=sb://x/;SharedAccessKeyName=n;SharedAccessKey=SECRET`, `Endpoint=sb://x/;SharedAccessKeyName=[redacted];SharedAccessKey=[redacted]`},
		"other param":       {`u?design=abc`, `u?design=abc`},
	} {
		t.Run(name, func(t *testing.T) {
			if got := scrubFields(t, defaultFieldNames(), tc.in); got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

// An empty list turns the field layer off; the shape and credential layers
// still run.
func TestProviderErrorFieldLayerOff(t *testing.T) {
	in := `{"api_key":"sk-proj-****abcd","password":"plain"}`
	if got := scrubFields(t, nil, in); got != `{"api_key":"[redacted]","password":"plain"}` {
		t.Fatalf("got %s", got)
	}
}

func TestProviderErrorPolicyConfig(t *testing.T) {
	if got := (config.ProviderErrorPolicy{}).FieldNames(); len(got) != len(config.DefaultCredentialFieldNames) {
		t.Fatalf("default %v", got)
	}
	empty := []string{}
	if got := (config.ProviderErrorPolicy{CredentialFieldNames: &empty}).FieldNames(); len(got) != 0 {
		t.Fatalf("empty list %v", got)
	}
	custom := []string{"X-Vendor-Secret", "x_vendor_secret", "OtherToken9"}
	if got := (config.ProviderErrorPolicy{CredentialFieldNames: &custom}).FieldNames(); strings.Join(got, ",") != "xvendorsecret,othertoken9" {
		t.Fatalf("normalized %v", got)
	}
	for _, bad := range [][]string{{"key"}, {"token"}, {"auth"}, {strings.Repeat("a", 65)}} {
		if err := (config.ProviderErrorPolicy{CredentialFieldNames: &bad}).Validate(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, name := range config.DefaultCredentialFieldNames {
		for _, control := range []string{"cachekey", "keyid", "tokencount", "tokentype", "tokenexpires"} {
			if strings.Contains(control, name) {
				t.Errorf("default %q hides %q", name, control)
			}
		}
	}
}

// Through a route, with the gateway's default list: a provider's 400 that
// carries a credential-named field reaches the client redacted.
func TestProviderErrorCredentialFieldOnRoute(t *testing.T) {
	s := fixture(t, "https://provider.example/v1")
	s.providerErrorNames = newNameMatcher(defaultFieldNames())
	c := s.config.Load()
	c.Models[0].Capabilities = []string{"chat", "moderations"}
	answer := `{"error":{"message":"bad","type":"invalid_request_error","code":"bad","subscription_key":"FAKE-SUB-0123","token_count":3}}`
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(answer)), ContentLength: int64(len(answer)), Request: r}, nil
	})
	r := httptest.NewRequest("POST", "/v1/moderations", strings.NewReader(`{"model":"public","input":"synthetic"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testToken)
	got := httptest.NewRecorder()
	s.Handler().ServeHTTP(got, r)
	body := got.Body.String()
	if got.Code != 400 || strings.Contains(body, "FAKE-SUB") || !strings.Contains(body, `"subscription_key":"[redacted]"`) || !strings.Contains(body, `"token_count":3`) {
		t.Fatalf("%d %s", got.Code, body)
	}
}

// The server reads the list once, at boot, from security.provider_errors.
func TestProviderErrorFieldNamesFromBootConfig(t *testing.T) {
	s := fixture(t, "https://provider.example/v1")
	if got := strings.Join(s.providerErrorFieldNames, ","); got != strings.Join(defaultFieldNames(), ",") {
		t.Fatalf("boot list %q", got)
	}
}

// Whole and byte-by-byte reads agree on bodies made of the characters the
// layers react to (quotes, escapes, separators, names, URL parameters), and a
// value under a credential name never comes out next to its key.
func TestProviderErrorFieldLayerIsReadSizeIndependent(t *testing.T) {
	pieces := []string{`"`, `\"`, `\\`, `\\\"`, `:`, ` `, "\n", `[`, `]`, `,`, `{`, `}`, `password`, `api_key`, `SECRET`, `x`, `?sig=`, `&`, `;AccountKey=`, `"`, `…`, `sk-proj-`}
	rng := rand.New(rand.NewPCG(208, 1))
	names := defaultFieldNames()
	for i := 0; i < 3000; i++ {
		var b strings.Builder
		for n := rng.IntN(40); n >= 0; n-- {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		scrubFields(t, names, b.String())
	}
	for _, in := range []string{`{"password":"SECRET"}`, `{"a":{"password": "SECRET"}}`, "{\"password\":\n\"SECRET\"}"} {
		if out := scrubFields(t, names, in); strings.Contains(out, "SECRET") {
			t.Fatalf("%s -> %s", in, out)
		}
	}
}

// Regression: JSON in, JSON out, whatever text the provider
// or the caller puts in its strings; and the cases the first model missed.
func TestProviderErrorFieldLayerKeepsJSONValid(t *testing.T) {
	names := defaultFieldNames()
	for name, tc := range map[string]struct{ in, want string }{
		"reflected key and quote":  {`{"error":{"message":"Invalid model 'password\": \"x'","type":"invalid_request_error","code":"model_not_found"}}`, `{"error":{"message":"Invalid model 'password\": \"[redacted]","type":"invalid_request_error","code":"model_not_found"}}`},
		"truncated quoted body":    {`{"error":{"message":"upstream error: {\"password\": \"abc...","type":"invalid_request_error","code":"bad"}}`, `{"error":{"message":"upstream error: {\"password\": \"[redacted]","type":"invalid_request_error","code":"bad"}}`},
		"name in a sibling field":  {`{"param":"api_key","message":"expected \": \" got visible text\""}`, `{"param":"api_key","message":"expected \": \" got visible text\""}`},
		"shifted key":              {`{"message":"bad: secret\": \"password\": \"SECRET\"}"}`, `{"message":"bad: secret\": \"[redacted]\": \"[redacted]\"}"}`},
		"scalars in an array":      {`{"password":["a", 1, null, "SECRET"]}`, `{"password":["[redacted]", 1, null, "[redacted]"]}`},
		"scalar first in an array": {`{"password":[1, true, "SECRET"]}`, `{"password":[1, true, "[redacted]"]}`},
		"python mapping":           {`{"error":{"message":"Error code: 401 - {'error': {'message': 'bad', 'api_key': 'SECRETVALUE'}}"}}`, `{"error":{"message":"Error code: 401 - {'error': {'message': 'bad', 'api_key': '[redacted]'}}"}}`},
		"apostrophes in prose":     {`{"error":{"message":"The user's password can't be empty: it's required"}}`, `{"error":{"message":"The user's password can't be empty: it's required"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			got := scrubFields(t, names, tc.in)
			if got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
			if json.Valid([]byte(tc.in)) && !json.Valid([]byte(got)) {
				t.Fatalf("valid JSON in, invalid out: %s", got)
			}
		})
	}
	// Random error bodies built by the JSON encoder, with names in keys and
	// in values, quotes, backslashes and quoted JSON in the strings: the
	// output is always valid JSON, and no value under a name survives.
	words := []string{"password", "api_key", "message", "type", "x", `"`, `\`, `": "`, `{"password":"v"}`, " ", "SECRET", "token_count", "[", "]"}
	rng := rand.New(rand.NewPCG(208, 2))
	for i := 0; i < 2000; i++ {
		obj := map[string]any{}
		for n := rng.IntN(5); n >= 0; n-- {
			var k, v strings.Builder
			for m := rng.IntN(3); m >= 0; m-- {
				k.WriteString(words[rng.IntN(len(words))])
			}
			for m := rng.IntN(4); m >= 0; m-- {
				v.WriteString(words[rng.IntN(len(words))])
			}
			switch rng.IntN(3) {
			case 0:
				obj[k.String()] = v.String()
			case 1:
				obj[k.String()] = []any{v.String(), 1}
			default:
				obj[k.String()] = rng.IntN(100)
			}
		}
		raw, _ := json.Marshal(map[string]any{"error": obj})
		got := scrubFields(t, names, string(raw))
		if !json.Valid([]byte(got)) {
			t.Fatalf("valid JSON in, invalid out:\n%s\n%s", raw, got)
		}
	}
}

func TestProviderErrorParameterForms(t *testing.T) {
	names := defaultFieldNames()
	for name, tc := range map[string]struct{ in, want string }{
		"space after semicolon": {`Server=db; Password=SECRET; User=u`, `Server=db; Password=[redacted]; User=u`},
		"leading parameter":     {`Password=SECRET;Server=db`, `Password=[redacted];Server=db`},
		"quoted leading":        {`"Password=SECRET;Server=db"`, `"Password=[redacted];Server=db"`},
		"cookie":                {`Cookie: a=1; session_token=SECRET`, `Cookie: a=1; session_token=[redacted]`},
		"prose sig":             {`"sig=abc is fine"`, `"sig=abc is fine"`},
	} {
		t.Run(name, func(t *testing.T) {
			if got := scrubFields(t, names, tc.in); got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}
