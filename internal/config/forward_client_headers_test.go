package config

import (
	"fmt"
	"strings"
	"testing"
)

func TestForwardClientHeadersValidation(t *testing.T) {
	ok := Provider{ID: "p", Protocol: "openai", ForwardClientHeaders: []string{"OpenAI-Beta", "anthropic-workspace-id", "Idempotency-Key", "x-tenant-route"}}
	if err := validateProviderHeaders(ok); err != nil {
		t.Fatal(err)
	}
	// anthropic-beta is forwarded explicitly only where the gateway does not
	// already forward it after validation.
	if err := validateProviderHeaders(Provider{ID: "p", Protocol: "openai", ForwardClientHeaders: []string{"anthropic-beta"}}); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]Provider{
		"authorization":         {ForwardClientHeaders: []string{"Authorization"}},
		"proxy authorization":   {ForwardClientHeaders: []string{"Proxy-Authorization"}},
		"x-api-key":             {ForwardClientHeaders: []string{"X-API-Key"}},
		"azure key":             {ForwardClientHeaders: []string{"api-key"}},
		"google key":            {ForwardClientHeaders: []string{"x-goog-api-key"}},
		"bfl key":               {ForwardClientHeaders: []string{"x-key"}},
		"apim key":              {ForwardClientHeaders: []string{"Ocp-Apim-Subscription-Key"}},
		"cookie":                {ForwardClientHeaders: []string{"Cookie"}},
		"set-cookie":            {ForwardClientHeaders: []string{"Set-Cookie"}},
		"hop-by-hop connection": {ForwardClientHeaders: []string{"Connection"}},
		"hop-by-hop keep-alive": {ForwardClientHeaders: []string{"Keep-Alive"}},
		"hop-by-hop te":         {ForwardClientHeaders: []string{"TE"}},
		"hop-by-hop trailer":    {ForwardClientHeaders: []string{"Trailer"}},
		"hop-by-hop upgrade":    {ForwardClientHeaders: []string{"Upgrade"}},
		"transfer-encoding":     {ForwardClientHeaders: []string{"Transfer-Encoding"}},
		"proxy prefix":          {ForwardClientHeaders: []string{"Proxy-Connection"}},
		"proxy prefix other":    {ForwardClientHeaders: []string{"Proxy-Anything"}},
		"host":                  {ForwardClientHeaders: []string{"Host"}},
		"content-type":          {ForwardClientHeaders: []string{"Content-Type"}},
		"content-encoding":      {ForwardClientHeaders: []string{"Content-Encoding"}},
		"accept-encoding":       {ForwardClientHeaders: []string{"Accept-Encoding"}},
		"traceparent":           {ForwardClientHeaders: []string{"traceparent"}},
		"tracestate":            {ForwardClientHeaders: []string{"tracestate"}},
		"baggage":               {ForwardClientHeaders: []string{"baggage"}},
		"request id":            {ForwardClientHeaders: []string{"X-Request-Id"}},
		"correlation id":        {ForwardClientHeaders: []string{"X-Correlation-Id"}},
		"gateway header":        {ForwardClientHeaders: []string{"X-Gateway-End-User"}},
		"sigv4 date":            {ForwardClientHeaders: []string{"X-Amz-Date"}},
		"sigv4 token":           {ForwardClientHeaders: []string{"x-amz-security-token"}},
		"anthropic version":     {ForwardClientHeaders: []string{"anthropic-version"}},
		"anthropic beta native": {Protocol: "anthropic", ForwardClientHeaders: []string{"anthropic-beta"}},
		"own credential header": {Auth: &ProviderAuth{Type: "header", Header: "X-Tenant-Key"}, ForwardClientHeaders: []string{"x-tenant-key"}},
		"invalid name":          {ForwardClientHeaders: []string{"bad header"}},
		"injection in name":     {ForwardClientHeaders: []string{"X-A\r\nAuthorization"}},
		"empty name":            {ForwardClientHeaders: []string{""}},
		"duplicate":             {ForwardClientHeaders: []string{"X-Route", "x-route"}},
		"also a fixed header":   {Headers: map[string]string{"X-Route": "a"}, ForwardClientHeaders: []string{"x-route"}},
		// The exact cache stores answers that set a cookie because no cookie
		// is ever sent to a provider: not as a fixed header either.
		"fixed cookie": {Headers: map[string]string{"Cookie": "a=b"}},
	} {
		p.ID = "p"
		if err := validateProviderHeaders(p); err == nil {
			t.Fatalf("%s accepted", name)
		} else if strings.Contains(err.Error(), "\r") {
			t.Fatalf("%s: error echoes control characters", name)
		}
	}
	many := Provider{ID: "p"}
	for i := 0; i < 17; i++ {
		many.ForwardClientHeaders = append(many.ForwardClientHeaders, fmt.Sprintf("X-H%d", i))
	}
	if validateProviderHeaders(many) == nil {
		t.Fatal("17 forwarded headers accepted")
	}
	many.ForwardClientHeaders = many.ForwardClientHeaders[:16]
	if err := validateProviderHeaders(many); err != nil {
		t.Fatal("16 forwarded headers refused", err)
	}
}
