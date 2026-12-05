package contentredaction

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
)

// validCNSFor completes 14 digits into a valid CNS.
func validCNSFor(t *testing.T, prefix string) string {
	t.Helper()
	for k := 0; k < 10; k++ {
		p := prefix[:13] + strconv.Itoa(k)
		sum := 0
		for i, c := range p {
			sum += int(c-'0') * (15 - i)
		}
		if d := (11 - sum%11) % 11; d < 10 {
			return p + strconv.Itoa(d)
		}
	}
	t.Fatal("no CNS")
	return ""
}

func TestChecksums(t *testing.T) {
	for _, c := range []struct {
		f    func(string) bool
		good []string
		bad  []string
	}{
		{validCPF, []string{"529.982.247-25", "52998224725"}, []string{"529.982.247-24", "111.111.111-11", "123.456.789-00"}},
		{validCNPJ, []string{"11.222.333/0001-81", "11222333000181"}, []string{"11.222.333/0001-82", "00.000.000/0000-00"}},
		{validCard, []string{"4111 1111 1111 1111", "5500-0000-0000-0004"}, []string{"4111 1111 1111 1112", "1234567890123"}},
		{validIBAN, []string{"GB82 WEST 1234 5698 7654 32", "DE89370400440532013000"}, []string{"GB82 WEST 1234 5698 7654 33"}},
		{validNIF, []string{"12345678Z", "X1234567L"}, []string{"12345678A"}},
		{validSSN, []string{"123-45-6789"}, []string{"000-12-3456", "666-12-3456", "123-00-4567"}},
	} {
		for _, g := range c.good {
			if !c.f(g) {
				t.Errorf("%q should be valid", g)
			}
		}
		for _, b := range c.bad {
			if c.f(b) {
				t.Errorf("%q should be invalid", b)
			}
		}
	}
	cns := validCNSFor(t, "70000000000000")
	if !validCNS(cns) || validCNS(cns[:14]+"0") && cns[14] != '0' {
		t.Fatalf("CNS check: %s", cns)
	}
}

func record(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	doc := map[string]any{"v": 1}
	for name, body := range parts {
		doc[name] = map[string]any{"content_type": "application/json", "format": "body", "encoding": "utf8", "body": body, "truncated": false}
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func bodyOf(t *testing.T, doc []byte, part string) string {
	t.Helper()
	var rec map[string]json.RawMessage
	if err := json.Unmarshal(doc, &rec); err != nil {
		t.Fatal(err)
	}
	var side struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(rec[part], &side); err != nil {
		t.Fatal(err)
	}
	return side.Body
}

func TestEssentialKeepsJSONShapeAndNumbersMarkers(t *testing.T) {
	cns := validCNSFor(t, "70000000000000")
	req := `{"model":"m","max_tokens":64,"temperature":0.2,"messages":[{"role":"user","content":"Oi, meu CPF é 529.982.247-25, e-mail maria@example.com, cartão 4111 1111 1111 1111, CNS ` + cns + `, fone +55 11 91234-5678, pedido ORD-20931 de 2026-12-03, commit 9f3a2b1c, <b>ok</b>"}],"tools":[{"type":"function","function":{"name":"update","arguments":"{\"email\":\"maria@example.com\",\"order_id\":\"ord_20931\",\"cpf\":\"52998224725\"}"}}]}`
	resp := `{"id":"r1","choices":[{"message":{"content":"Anotado: maria@example.com e 529.982.247-25."}}],"usage":{"prompt_tokens":10}}`
	out, report, err := Redact(context.Background(), config.ContentRedactionService{}, config.ContentRedaction{}, record(t, map[string]string{"request": req, "response": resp}))
	if err != nil {
		t.Fatal(err)
	}
	got := bodyOf(t, out, "request")
	for _, leak := range []string{"529.982.247-25", "52998224725", "maria@example.com", "4111 1111 1111 1111", cns, "91234-5678"} {
		if strings.Contains(got, leak) {
			t.Fatalf("leaked %q: %s", leak, got)
		}
	}
	for _, kept := range []string{`"max_tokens":64`, `"temperature":0.2`, "ORD-20931", "2026-12-03", "9f3a2b1c", "ord_20931", "<b>ok</b>", `"name":"update"`} {
		if !strings.Contains(got, kept) {
			t.Fatalf("lost %q: %s", kept, got)
		}
	}
	if !strings.HasPrefix(got, `{"model":"m","max_tokens":64,`) {
		t.Fatalf("key order changed: %s", got)
	}
	if !strings.Contains(got, `[BR_CPF_1]`) || strings.Contains(got, `[BR_CPF_2]`) {
		t.Fatalf("the same CPF, written two ways, must be one marker: %s", got)
	}
	// Tool arguments stay a JSON string with the markers inside.
	var parsed map[string]any
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatal(err)
	}
	args := parsed["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"].(string)
	if !strings.Contains(args, `"email":"[EMAIL_ADDRESS_1]"`) {
		t.Fatalf("arguments: %s", args)
	}
	answer := bodyOf(t, out, "response")
	if !strings.Contains(answer, "[EMAIL_ADDRESS_1]") || !strings.Contains(answer, "[BR_CPF_1]") {
		t.Fatalf("the same value must keep its marker across the record: %s", answer)
	}
	if report.Counts["BR_CPF"] < 2 || report.Incomplete || report.Level != "essential" {
		t.Fatalf("report %+v", report)
	}
	var rec map[string]json.RawMessage
	_ = json.Unmarshal(out, &rec)
	if !strings.Contains(string(rec["redaction"]), `"level":"essential"`) {
		t.Fatalf("record has no report: %s", rec["redaction"])
	}
}

func TestAllowEntitiesOffAndBinary(t *testing.T) {
	body := `{"q":"ligue (11) 91234-5678 ou escreva para a@b.com.br"}`
	out, _, err := Redact(context.Background(), config.ContentRedactionService{}, config.ContentRedaction{Entities: []string{"EMAIL_ADDRESS"}}, record(t, map[string]string{"request": body}))
	if err != nil {
		t.Fatal(err)
	}
	if got := bodyOf(t, out, "request"); !strings.Contains(got, "91234-5678") || strings.Contains(got, "a@b.com.br") {
		t.Fatalf("entities filter: %s", got)
	}
	out, _, _ = Redact(context.Background(), config.ContentRedactionService{}, config.ContentRedaction{Allow: []string{`.*@b\.com\.br`}}, record(t, map[string]string{"request": body}))
	if got := bodyOf(t, out, "request"); !strings.Contains(got, "a@b.com.br") || strings.Contains(got, "91234-5678") {
		t.Fatalf("allow: %s", got)
	}
	doc := record(t, map[string]string{"request": body})
	out, _, _ = Redact(context.Background(), config.ContentRedactionService{}, config.ContentRedaction{Level: "off"}, doc)
	if string(out) != string(doc) {
		t.Fatal("level off must leave the record as it is")
	}
	bin := []byte(`{"v":1,"request":{"format":"body","encoding":"base64","body":"AAEC","truncated":false}}`)
	_, report, err := Redact(context.Background(), config.ContentRedactionService{}, config.ContentRedaction{}, bin)
	if err != nil || !report.Incomplete {
		t.Fatalf("a binary body must be reported: %+v %v", report, err)
	}
	if _, _, err := Redact(context.Background(), config.ContentRedactionService{}, config.ContentRedaction{}, []byte(`[1]`)); err == nil {
		t.Fatal("a record that is not an object must fail, so nothing is stored")
	}
}

func TestPlainTextAndStreamText(t *testing.T) {
	doc := []byte(`{"v":1,"response":{"format":"stream_text","encoding":"utf8","body":"Seu CNPJ 11.222.333/0001-81 foi salvo.","truncated":true}}`)
	out, _, err := Redact(context.Background(), config.ContentRedactionService{}, config.ContentRedaction{}, doc)
	if err != nil {
		t.Fatal(err)
	}
	if got := bodyOf(t, out, "response"); got != "Seu CNPJ [BR_CNPJ_1] foi salvo." {
		t.Fatalf("%q", got)
	}
}

func TestStrictUsesServiceWithCharacterOffsets(t *testing.T) {
	var seen analyzeRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seen)
		var out []analyzeResult
		for _, name := range []string{"José Antônio", "Rua Augusta, 1500", "maria"} {
			i := strings.Index(seen.Text, name)
			if i < 0 {
				continue
			}
			start := utf8.RuneCountInString(seen.Text[:i])
			typ := "PERSON"
			if strings.HasPrefix(name, "Rua") {
				typ = "LOCATION"
			}
			out = append(out, analyzeResult{EntityType: typ, Start: start, End: start + utf8.RuneCountInString(name), Score: 0.9})
		}
		out = append(out, analyzeResult{EntityType: "PERSON", Start: 0, End: 2, Score: 0.1}) // under the threshold
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()
	req := `{"messages":[{"role":"user","content":"Olá, sou José Antônio, CPF 529.982.247-25, moro na Rua Augusta, 1500."}]}`
	resp := `{"choices":[{"message":{"content":"Certo, maria, anotado."}}]}`
	svc := config.ContentRedactionService{URL: srv.URL, Language: "pt"}
	out, report, err := Redact(context.Background(), svc, config.ContentRedaction{Level: "strict"}, record(t, map[string]string{"request": req, "response": resp}))
	if err != nil {
		t.Fatal(err)
	}
	got := bodyOf(t, out, "request")
	want := `Olá, sou [PERSON_1], CPF [BR_CPF_1], moro na [LOCATION_1].`
	if !strings.Contains(got, want) {
		t.Fatalf("got %s", got)
	}
	if a := bodyOf(t, out, "response"); !strings.Contains(a, "Certo, [PERSON_2], anotado.") {
		t.Fatalf("response %s", a)
	}
	if seen.Language != "pt" || report.Incomplete || report.Counts["PERSON"] != 2 {
		t.Fatalf("seen %+v report %+v", seen, report)
	}
}

func TestStrictFailureKeepsEssential(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	doc := record(t, map[string]string{"request": `{"q":"sou Ana, CPF 529.982.247-25"}`})
	for _, svc := range []config.ContentRedactionService{{URL: srv.URL}, {}} {
		out, report, err := Redact(context.Background(), svc, config.ContentRedaction{Level: "strict"}, doc)
		if err != nil {
			t.Fatal(err)
		}
		if got := bodyOf(t, out, "request"); !strings.Contains(got, "[BR_CPF_1]") || !report.Incomplete || report.Reason == "" {
			t.Fatalf("%s %+v", got, report)
		}
	}
}

func TestHookRegistered(t *testing.T) {
	if eehooks.RedactStoredContent == nil {
		t.Fatal("init did not register the hook")
	}
}

// TestStrictAgainstReferenceService runs against the reference detector
// (deploy/pii-detector) when GATEWAY_TEST_PII_DETECTOR_URL names it.
func TestStrictAgainstReferenceService(t *testing.T) {
	url := os.Getenv("GATEWAY_TEST_PII_DETECTOR_URL")
	if url == "" {
		t.Skip("set GATEWAY_TEST_PII_DETECTOR_URL to the reference detector's /analyze")
	}
	req := `{"messages":[` +
		`{"role":"user","content":"Olá, sou josé antônio da silva, moro na Rua Augusta, 1500, São Paulo. CPF 529.982.247-25."},` +
		`{"role":"user","content":"Hi, I'm Mara Jensen, send it to 221 Baker Street, London instead. Passport FZ123456."},` +
		`{"role":"user","content":"Hola, soy Lucía Fernández, vivo en Calle Mayor 12, Madrid."}],` +
		`"tools":[{"type":"function","function":{"name":"ship","arguments":"{\"name\":\"mara jensen\",\"order_id\":\"ord_20931\"}"}}]}`
	svc := config.ContentRedactionService{URL: url, TimeoutMS: 30000}
	out, report, err := Redact(context.Background(), svc, config.ContentRedaction{Level: "strict"}, record(t, map[string]string{"request": req}))
	if err != nil {
		t.Fatal(err)
	}
	got := bodyOf(t, out, "request")
	for _, leak := range []string{"josé antônio", "Rua Augusta", "529.982.247-25", "Mara Jensen", "mara jensen", "Baker Street", "FZ123456", "Lucía Fernández", "Calle Mayor"} {
		if strings.Contains(got, leak) {
			t.Errorf("leaked %q", leak)
		}
	}
	if !strings.Contains(got, "ord_20931") || report.Incomplete {
		t.Fatalf("report %+v: %s", report, got)
	}
	t.Logf("%+v\n%s", report.Counts, got)
}
