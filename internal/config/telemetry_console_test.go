package config

import "testing"

// telemetry.otlp.console_url is the console's absolute address; the link
// adds its own fragment.
func TestTelemetryConsoleURL(t *testing.T) {
	for raw, ok := range map[string]bool{"": true, "https://gw.example.com/console/": true, "http://127.0.0.1:8080": true,
		"gw.example.com": false, "ftp://gw": false, "https://u:p@gw": false, "https://gw/?a=1": false, "https://gw/#/x": false} {
		if err := (Telemetry{OTLP: OTLPEndpoints{ConsoleURL: raw}}).Validate(); (err == nil) != ok {
			t.Fatal(raw, err)
		}
	}
	got := Telemetry{OTLP: OTLPEndpoints{ConsoleURL: "https://gw.example.com/console/"}}.CaptureResource("1", func(string) string { return "" }).Resource()
	if got.ConsoleURL != "https://gw.example.com/console" {
		t.Fatal(got.ConsoleURL)
	}
}
