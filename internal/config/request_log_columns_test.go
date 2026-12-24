package config

import "testing"

func TestRequestLogColumnsDefaultAndDependency(t *testing.T) {
	c := extensionConfig(t)
	if !c.FeatureRequested("request_log_columns") || !KnownFeature("request_log_columns") || !RuntimeMutableFeature("request_log_columns") {
		t.Fatal("log columns must default on and be runtime mutable")
	}
	assertRequiredFeatureEdges(t, "request_log_columns", "request_logs")
}
