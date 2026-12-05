package config

import "testing"

func TestRequestLogColumnsOptInAndDependency(t *testing.T) {
	c := extensionConfig(t)
	if c.Features["request_log_columns"] || !KnownFeature("request_log_columns") || !RuntimeMutableFeature("request_log_columns") {
		t.Fatal("log columns must be opt-in runtime")
	}
	c.Features["request_log_columns"] = true
	c.Features["request_logs"] = false
	if c.Validate() == nil {
		t.Fatal("accepted columns without logs")
	}
	c.Features["request_logs"] = true
	if e := c.Validate(); e != nil {
		t.Fatal(e)
	}
}
