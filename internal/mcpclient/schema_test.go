package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSchemaSupportedSubsetAndValidation(t *testing.T) {
	raw := json.RawMessage(`{"type":"object","properties":{"city":{"type":"string","minLength":2,"maxLength":12},"count":{"type":"integer","minimum":1,"maximum":200},"tags":{"type":"array","items":{"type":"string","enum":["a","b"]},"maxItems":2}},"required":["city"],"additionalProperties":false}`)
	s, e := CompileSchema(context.Background(), raw)
	if e != nil {
		t.Fatal(e)
	}
	for _, v := range []string{`{"city":"São Paulo","count":1e2,"tags":["a","b"]}`, `{"city":"SP"}`} {
		if e := s.Validate(context.Background(), json.RawMessage(v)); e != nil {
			t.Fatalf("valid %s: %v", v, e)
		}
	}
	for _, v := range []string{`{}`, `{"city":"S"}`, `{"city":"SP","count":1.1}`, `{"city":"SP","count":201}`, `{"city":"SP","extra":true}`, `{"city":"SP","tags":["a","c"]}`, `{"city":"SP","count":1e999999999}`, `{"city":"SP","city":null}`, `[]`} {
		if e := s.Validate(context.Background(), json.RawMessage(v)); e == nil {
			t.Fatalf("accepted %s", v)
		}
	}
}
func TestSchemaRejectsIOAndUnboundedConstructs(t *testing.T) {
	for _, raw := range []string{`{"type":"object","$ref":"https://attacker.invalid/schema"}`, `{"type":"object","properties":{"x":{"pattern":"(a+)+$"}}}`, `{"type":"object","allOf":[{}]}`, `{"type":"object","properties":{"x":{"minimum":1e999999}}}`, `{"type":"object","type":"array"}`, `{"type":"object","properties":{"x":{"format":"uri"}}}`} {
		if _, e := CompileSchema(context.Background(), json.RawMessage(raw)); e == nil {
			t.Fatalf("unsupported schema accepted: %s", raw)
		}
	}
}
func TestSchemaCancellationAndDepthHaveNoWorker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := CompileSchema(ctx, json.RawMessage(`{"type":"object"}`)); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	s, e := CompileSchema(context.Background(), json.RawMessage(`{"type":"object"}`))
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Validate(ctx, json.RawMessage(`{}`)); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	deep := `{"a":` + strings.Repeat(`[`, 5000) + `0` + strings.Repeat(`]`, 5000) + `}`
	started := time.Now()
	if e = s.Validate(context.Background(), json.RawMessage(deep)); e == nil {
		t.Fatal("deep input accepted")
	}
	if time.Since(started) > time.Second {
		t.Fatal("validation exceeded local budget")
	}
}

// A root-level oneOf, anyOf or allOf of object schemas keeps its tool;
// a nested combinator stays outside the profile.
func TestSchemaRootUnions(t *testing.T) {
	ctx := context.Background()
	byID := `{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`
	byName := `{"type":"object","properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}`
	cases := map[string]struct {
		schema string
		ok     []string
		bad    []string
	}{
		"oneOf": {`{"oneOf":[` + byID + `,` + byName + `]}`, []string{`{"id":"a"}`, `{"name":"b"}`}, []string{`{}`, `{"id":"a","name":"b"}`, `{"id":7}`, `"a"`}},
		"anyOf": {`{"anyOf":[` + byID + `,{"type":"object","required":["id"]}]}`, []string{`{"id":"a"}`, `{"id":7}`}, []string{`{"name":"b"}`}},
		"allOf": {`{"type":"object","allOf":[{"type":"object","required":["id"]},{"type":"object","required":["name"]}]}`, []string{`{"id":1,"name":2}`}, []string{`{"id":1}`}},
	}
	for name, tc := range cases {
		s, err := CompileSchema(ctx, json.RawMessage(tc.schema))
		if err != nil {
			t.Fatal(name, err)
		}
		for _, args := range tc.ok {
			if err := s.Validate(ctx, json.RawMessage(args)); err != nil {
				t.Errorf("%s refused %s: %v", name, args, err)
			}
		}
		for _, args := range tc.bad {
			if err := s.Validate(ctx, json.RawMessage(args)); err == nil {
				t.Errorf("%s accepted %s", name, args)
			}
		}
	}
	for _, schema := range []string{
		`{"type":"object","properties":{"x":{"oneOf":[{"type":"string"}]}}}`, // nested
		`{"oneOf":[{"type":"string"}]}`,                                      // branch not an object
		`{"oneOf":[` + byID + `],"anyOf":[` + byName + `]}`,                  // two combinators
		`{"type":"string","oneOf":[` + byID + `]}`,                           // root typed otherwise
		`{"oneOf":[]}`,
		`{}`,
	} {
		if _, err := CompileSchema(ctx, json.RawMessage(schema)); err == nil {
			t.Errorf("accepted %s", schema)
		}
	}
}
