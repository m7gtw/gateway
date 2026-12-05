package loadprobe

import (
	"context"
	"testing"
	"time"
)

func TestMixedProbeExercisesGatewayAndReleasesResources(t *testing.T) {
	options := Options{Requests: 24, Concurrency: 4, StreamPercent: 50, PayloadBytes: 32, DestinationConcurrency: 2, ProviderDelay: time.Millisecond}
	report, err := Run(context.Background(), options)
	if err != nil || report.Completed != 24 || report.Statuses[200] != 24 || report.Errors != 0 || report.StreamRequests == 0 || report.JSONRequests == 0 || report.ProviderCalls != 24 || report.BytesRead == 0 || report.P99MS < report.P50MS {
		t.Fatalf("report=%+v %v", report, err)
	}
}
func TestProbeBoundsAndSyntheticFaults(t *testing.T) {
	if _, err := Run(context.Background(), Options{}); err == nil {
		t.Fatal("unbounded/invalid probe accepted")
	}
	report, err := Run(context.Background(), Options{Requests: 12, Concurrency: 3, StreamPercent: 50, PayloadBytes: 16, DestinationConcurrency: 2, FailureEvery: 3})
	if err != nil || report.Statuses[503] != 4 || report.Completed != 12 {
		t.Fatalf("controlled fault=%+v %v", report, err)
	}
}
func TestPercentilesUseNearestRank(t *testing.T) {
	values := []time.Duration{time.Millisecond, 2 * time.Millisecond, 3 * time.Millisecond, 4 * time.Millisecond}
	if percentile(values, 50) != 2 || percentile(values, 95) != 4 || percentile(nil, 99) != 0 {
		t.Fatal("incorrect percentile")
	}
}
