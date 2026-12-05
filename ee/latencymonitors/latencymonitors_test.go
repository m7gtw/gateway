package latencymonitors

import "testing"

func TestValue(t *testing.T) {
	if value(1000, 0) != nil {
		t.Fatal("a window without a trace has no value")
	}
	// 3 traces in 4,500,500 µs: 1,500,167 µs each, rounded, in ms.
	if v := value(4500500, 3); v == nil || *v != 1500.167 {
		t.Fatalf("average = %v", v)
	}
}
