package openapitools

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/mcpclient"
)

const petstore = `openapi: 3.0.3
info: {title: Pets, version: "1.2"}
servers: [{url: "https://api.example.com/v1"}]
components:
  securitySchemes:
    bearer: {type: http, scheme: bearer}
    cookie: {type: apiKey, in: cookie, name: sid}
  parameters:
    PetID: {name: petId, in: path, required: true, schema: {type: integer, minimum: 1}}
  schemas:
    Pet:
      type: object
      required: [name]
      properties:
        name: {type: string, maxLength: 64, format: hostname}
        tags: {type: array, items: {type: string}}
security: [{bearer: []}]
paths:
  /pets:
    get:
      operationId: listPets
      summary: List pets
      security: []
      parameters:
        - {name: limit, in: query, schema: {type: integer, maximum: 100}}
        - {name: tag, in: query, schema: {type: array, items: {type: string}}}
        - {name: X-Trace, in: header, schema: {type: string}}
      responses:
        "200": {description: ok, content: {application/json: {schema: {type: array, items: {$ref: "#/components/schemas/Pet"}}}}}
    post:
      operationId: createPet
      requestBody:
        required: true
        content: {application/json: {schema: {$ref: "#/components/schemas/Pet"}}}
      responses: {"201": {description: created}}
  /pets/{petId}:
    parameters: [{$ref: "#/components/parameters/PetID"}]
    get: {operationId: getPet, responses: {"200": {description: ok}}}
    delete: {responses: {"204": {description: gone}}}
    patch:
      operationId: patchPet
      requestBody: {content: {application/json: {schema: {oneOf: [{type: object}, {type: string}]}}}}
      responses: {"200": {description: ok}}
  /admin:
    post:
      operationId: adminOnly
      security: [{cookie: []}]
      responses: {"200": {description: ok}}
`

func TestGenerateSupportedProfile(t *testing.T) {
	res, err := Generate([]byte(petstore), Options{MaxBytes: 1 << 20, MaxOperations: 16, SecurityScheme: "bearer"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "Pets" || res.Version != "1.2" || res.OpenAPIVersion != "3.0.3" || len(res.SpecSHA256) != 64 || res.SecurityHeader != "Authorization" || res.SecurityPrefix != "Bearer " {
		t.Fatalf("%+v", res)
	}
	byName := map[string]Operation{}
	for _, op := range res.Operations {
		byName[op.Tool] = op
	}
	list := byName["listPets"]
	if !list.ReadOnly || list.Credential || len(list.Params) != 2 || len(list.Unsupported) != 0 || len(list.OutputSchema) == 0 {
		t.Fatalf("listPets %+v", list)
	}
	if !strings.Contains(strings.Join(list.Notes, ";"), "optional header parameter X-Trace") {
		t.Fatal("header parameter not reported", list.Notes)
	}
	create := byName["createPet"]
	if create.ReadOnly || !create.Credential || !create.Body || !create.BodyRequire || len(create.Unsupported) != 0 {
		t.Fatalf("createPet %+v", create)
	}
	if !strings.Contains(strings.Join(create.Notes, ";"), "format is not enforced") {
		t.Fatal("dropped format not reported", create.Notes)
	}
	if get := byName["getPet"]; len(get.Params) != 1 || get.Params[0].In != "path" || !get.Params[0].Required {
		t.Fatalf("shared path parameter %+v", get)
	}
	if del, ok := byName["delete_pets_petId"]; !ok || del.Method != "DELETE" || del.ReadOnly {
		t.Fatalf("derived name %+v", res.Operations)
	}
	if len(byName["patchPet"].Unsupported) == 0 || len(byName["adminOnly"].Unsupported) == 0 {
		t.Fatal("combinator body or foreign security scheme accepted")
	}
	// Every supported input schema compiles in the gateway's argument
	// validator, and validation follows the mapping.
	for _, op := range res.Operations {
		if len(op.Unsupported) > 0 {
			continue
		}
		schema, err := mcpclient.CompileSchema(context.Background(), op.InputSchema)
		if err != nil {
			t.Fatalf("%s schema outside the validated subset: %s", op.Tool, op.InputSchema)
		}
		if op.Tool == "createPet" {
			if schema.Validate(context.Background(), json.RawMessage(`{"body":{"name":"rex"}}`)) != nil || schema.Validate(context.Background(), json.RawMessage(`{"body":{}}`)) == nil || schema.Validate(context.Background(), json.RawMessage(`{"body":{"name":"x"},"extra":1}`)) == nil {
				t.Fatal("createPet validation")
			}
		}
	}
	// The hash pins the mapping, not only the schema.
	moved := create
	moved.Method = "DELETE"
	if moved.Hash("b") == create.Hash("b") || create.Hash("a") == create.Hash("b") {
		t.Fatal("hash ignores the method or the binding")
	}
	again, _ := Generate([]byte(petstore), Options{MaxBytes: 1 << 20, MaxOperations: 16, SecurityScheme: "bearer"})
	for i := range again.Operations {
		if again.Operations[i].Hash("") != res.Operations[i].Hash("") {
			t.Fatal("generation is not deterministic")
		}
	}
}

func TestGenerateRefusesUnsafeDocuments(t *testing.T) {
	bomb := "a: &a [x,x,x,x,x,x,x,x,x]\nb: &b [*a,*a,*a,*a,*a,*a,*a,*a,*a]\nc: &c [*b,*b,*b,*b,*b,*b,*b,*b,*b]\nd: &d [*c,*c,*c,*c,*c,*c,*c,*c,*c]\ne: &e [*d,*d,*d,*d,*d,*d,*d,*d,*d]\nf: &f [*e,*e,*e,*e,*e,*e,*e,*e,*e]\ng: [*f,*f,*f,*f,*f,*f,*f,*f,*f]\n"
	for name, doc := range map[string]string{
		"swagger 2":      `{"swagger":"2.0","paths":{"/a":{"get":{}}}}`,
		"empty paths":    `{"openapi":"3.1.0","paths":{}}`,
		"not an object":  `[1,2]`,
		"two documents":  "openapi: 3.0.0\npaths: {/a: {get: {}}}\n---\nopenapi: 3.0.0\n",
		"alias bomb":     bomb,
		"unknown scheme": `{"openapi":"3.0.0","paths":{"/a":{"get":{}}}}`,
		"too large":      strings.Repeat(" ", 2048),
	} {
		opts := Options{MaxBytes: 1024, MaxOperations: 4}
		if name == "unknown scheme" {
			opts.SecurityScheme = "missing"
		}
		if _, err := Generate([]byte(doc), opts); err == nil {
			t.Fatal(name, "accepted")
		}
	}
	many := `{"openapi":"3.0.0","paths":{"/a":{"get":{},"post":{},"put":{}}}}`
	if _, err := Generate([]byte(many), Options{MaxBytes: 1024, MaxOperations: 2}); err == nil {
		t.Fatal("operation bound ignored")
	}
	// Remote and external references are never fetched: the operation is
	// unsupported, not resolved.
	remote := `{"openapi":"3.0.0","paths":{"/a":{"post":{"operationId":"a","requestBody":{"content":{"application/json":{"schema":{"$ref":"https://evil.example/schema.json"}}}}}}}}`
	res, err := Generate([]byte(remote), Options{MaxBytes: 4096, MaxOperations: 4})
	if err != nil || len(res.Operations) != 1 || len(res.Operations[0].Unsupported) == 0 {
		t.Fatal("remote ref", err, res.Operations)
	}
	// A cyclic reference ends at the bound.
	cyclic := `{"openapi":"3.0.0","components":{"schemas":{"A":{"$ref":"#/components/schemas/B"},"B":{"$ref":"#/components/schemas/A"}}},"paths":{"/a":{"post":{"operationId":"a","requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/A"}}}}}}}}`
	if res, err := Generate([]byte(cyclic), Options{MaxBytes: 4096, MaxOperations: 4}); err != nil || len(res.Operations[0].Unsupported) == 0 {
		t.Fatal("cyclic ref", err)
	}
	// A path parameter that could traverse is a template the gateway fills
	// with escaping; a template without a parameter is unsupported.
	orphan := `{"openapi":"3.0.0","paths":{"/a/{id}":{"get":{"operationId":"a"}}}}`
	if res, _ := Generate([]byte(orphan), Options{MaxBytes: 4096, MaxOperations: 4}); len(res.Operations[0].Unsupported) == 0 {
		t.Fatal("orphan template accepted")
	}
	for _, name := range []string{"Host", "Accept", "User-Agent"} {
		header := `{"openapi":"3.0.0","components":{"securitySchemes":{"k":{"type":"apiKey","in":"header","name":"` + name + `"}}},"paths":{"/a":{"get":{}}}}`
		if _, err := Generate([]byte(header), Options{MaxBytes: 4096, MaxOperations: 4, SecurityScheme: "k"}); err == nil {
			t.Fatal("credential header accepted:", name)
		}
	}
	// A literal outside escaped-path characters would be re-escaped by the
	// HTTP client and turn an escaped argument back into a separator.
	for _, p := range []string{"/items|x/{id}", "/a b/{id}", "/a/../{id}", "//{id}"} {
		doc := `{"openapi":"3.0.0","paths":{"` + p + `":{"get":{"operationId":"a","parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}}]}}}}`
		if res, _ := Generate([]byte(doc), Options{MaxBytes: 4096, MaxOperations: 4}); len(res.Operations) != 1 || len(res.Operations[0].Unsupported) == 0 {
			t.Fatal("unsafe template accepted:", p)
		}
	}
	if _, err := Generate([]byte(`{"openapi":"3.0.0","info":{"title":"a\u0000b"},"paths":{"/a":{"get":{}}}}`), Options{MaxBytes: 4096, MaxOperations: 4}); err == nil {
		t.Fatal("NUL accepted")
	}
}

// Nested references are copied wherever they are used; a few kilobytes used
// to expand into gigabytes. The node budget ends the expansion.
func TestGenerateBoundsReferenceExpansion(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"openapi":"3.0.0","components":{"schemas":{`)
	for k := 0; k < 6; k++ {
		b.WriteString(`"S` + string(rune('0'+k)) + `":{"type":"object","properties":{`)
		for i := 0; i < 64; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(`"p` + strings.Repeat("x", i%8) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `":{"$ref":"#/components/schemas/S` + string(rune('1'+k)) + `"}`)
		}
		b.WriteString(`}},`)
	}
	b.WriteString(`"S6":{"type":"string"}}},"paths":{"/a":{"post":{"operationId":"a","requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/S0"}}}}}}}}`)
	res, err := Generate([]byte(b.String()), Options{MaxBytes: 1 << 20, MaxOperations: 4})
	if err != nil || len(res.Operations) != 1 || len(res.Operations[0].Unsupported) == 0 || len(res.Operations[0].InputSchema) > maxToolSchemaBytes {
		t.Fatal("expansion not bounded", err)
	}
}

// A large enum behind a reference used to be copied 4096 times before the
// size check; the text budget stops it while converting.
func TestGenerateBoundsCopiedValues(t *testing.T) {
	enum := make([]string, 60)
	for i := range enum {
		enum[i] = `"` + strings.Repeat("v", 200) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `"`
	}
	var props1, props0 []string
	for i := 0; i < 64; i++ {
		props1 = append(props1, `"e`+string(rune('a'+i%26))+string(rune('a'+i/26))+`":{"$ref":"#/components/schemas/E"}`)
		props0 = append(props0, `"s`+string(rune('a'+i%26))+string(rune('a'+i/26))+`":{"$ref":"#/components/schemas/S1"}`)
	}
	doc := `{"openapi":"3.0.0","components":{"schemas":{"E":{"type":"string","enum":[` + strings.Join(enum, ",") + `]},"S1":{"type":"object","properties":{` + strings.Join(props1, ",") + `}},"S0":{"type":"object","properties":{` + strings.Join(props0, ",") + `}}}},"paths":{"/a":{"post":{"operationId":"a","requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/S0"}}}}}}}}`
	res, err := Generate([]byte(doc), Options{MaxBytes: 1 << 20, MaxOperations: 4})
	if err != nil || len(res.Operations[0].Unsupported) == 0 || !strings.Contains(strings.Join(res.Operations[0].Unsupported, ";"), "256 KiB") {
		t.Fatal("copied values not bounded", err, res.Operations[0].Unsupported)
	}
	for _, n := range []string{"1e-70", "1e1000000", "123456789012345678901234567890123456789012345678901234567890123456789"} {
		d := `{"openapi":"3.0.0","paths":{"/a":{"get":{"operationId":"a","parameters":[{"name":"x","in":"query","schema":{"type":"number","maximum":` + n + `}}]}}}}`
		if res, err := Generate([]byte(d), Options{MaxBytes: 4096, MaxOperations: 4}); err != nil || len(res.Operations[0].Unsupported) == 0 {
			t.Fatal("number out of range accepted:", n, err)
		}
	}
}

// A large default behind many references used to be walked once per
// reference after the budget was spent; generation must stay fast.
func TestGenerateStopsWorkOnceBudgetIsSpent(t *testing.T) {
	values := make([]string, 20000)
	for i := range values {
		values[i] = "7"
	}
	params := make([]string, 2000)
	for i := range params {
		params[i] = `{"$ref":"#/components/parameters/P` + strconv.Itoa(i) + `"}`
	}
	comps := make([]string, 2000)
	for i := range comps {
		comps[i] = `"P` + strconv.Itoa(i) + `":{"name":"p` + strconv.Itoa(i) + `","in":"query","schema":{"$ref":"#/components/schemas/D"}}`
	}
	doc := `{"openapi":"3.0.0","components":{"schemas":{"D":{"type":"array","items":{"type":"integer"},"default":[` + strings.Join(values, ",") + `]}},"parameters":{` + strings.Join(comps, ",") + `}},"paths":{"/a":{"get":{"operationId":"a","parameters":[` + strings.Join(params, ",") + `]}}}}`
	started := time.Now()
	res, err := Generate([]byte(doc), Options{MaxBytes: 1 << 20, MaxOperations: 4})
	if err != nil || len(res.Operations[0].Unsupported) == 0 || time.Since(started) > 5*time.Second {
		t.Fatal("spent budget kept working", err, time.Since(started))
	}
}

// JSONB prints 1e2 as 100: numbers are canonical before hashing.
func TestHashCanonicalNumbers(t *testing.T) {
	a := Operation{Tool: "a", InputSchema: json.RawMessage(`{"maximum":1e2,"minimum":1.50}`)}
	b := Operation{Tool: "a", InputSchema: json.RawMessage(`{"minimum":1.5,"maximum":100}`)}
	if a.Hash("x") != b.Hash("x") {
		t.Fatal("number forms hash differently")
	}
}
