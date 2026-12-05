package config

import (
	"testing"
	"time"
)

func TestNetworkAdmissionDefaultsAndBounds(t *testing.T) {
	var n Network
	if n.InflightLimit() != 512 || n.BufferedRequestBytes() != 256<<20 || n.AdmissionWait() != 2*time.Second {
		t.Fatalf("defaults: %d %d %s", n.InflightLimit(), n.BufferedRequestBytes(), n.AdmissionWait())
	}
	for _, tc := range []struct {
		name string
		n    Network
		ok   bool
	}{
		{"defaults", Network{}, true},
		{"fail fast", Network{InflightWait: "0s"}, true},
		{"tuned", Network{MaxInflightRequests: 4096, MaxBufferedRequestMiB: 1024, InflightWait: "500ms"}, true},
		{"typo is not zero", Network{InflightWait: "2 seconds"}, false},
		{"wait too long", Network{InflightWait: "31s"}, false},
		{"negative slots", Network{MaxInflightRequests: -1}, false},
		{"too many slots", Network{MaxInflightRequests: 100001}, false},
		// 8 MiB is the largest body accepted; a smaller budget admits nothing big.
		{"buffer below one request", Network{MaxBufferedRequestMiB: 4}, false},
	} {
		c := &Config{Network: tc.n}
		if err := c.ValidateNetwork(); (err == nil) != tc.ok {
			t.Fatalf("%s: err=%v", tc.name, err)
		}
	}
}
