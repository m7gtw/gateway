package config

import "testing"

func TestProviderHeadersValidation(t *testing.T) {
	ok := Provider{ID: "p", Headers: map[string]string{"anthropic-workspace-id": "wrkspc_1", "OpenAI-Project": "proj_1"}}
	if err := validateProviderHeaders(ok); err != nil {
		t.Fatal(err)
	}
	for name, headers := range map[string]map[string]string{
		"credential header": {"Authorization": "Bearer x"},
		"vendor credential": {"x-api-key": "k"},
		"case insensitive":  {"X-Goog-Api-Key": "k"},
		"tracing":           {"traceparent": "00-x"},
		"sigv4":             {"X-Amz-Security-Token": "t"},
		"header injection":  {"X-Route": "a\r\nAuthorization: Bearer x"},
		"empty value":       {"X-Route": ""},
		"invalid name":      {"bad header": "x"},
	} {
		if err := validateProviderHeaders(Provider{ID: "p", Headers: headers}); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	many := map[string]string{}
	for i := 0; i < 17; i++ {
		many["X-H"+string(rune('a'+i))] = "v"
	}
	if validateProviderHeaders(Provider{ID: "p", Headers: many}) == nil {
		t.Fatal("17 headers accepted")
	}
}
