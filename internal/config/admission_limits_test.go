package config

import (
	"math"
	"testing"
)

func TestRelayAdmissionDefaultsAndDisabledLegacy(t *testing.T) {
	n := Network{MaxRelayStreams: 7, MaxRelayBufferMiB: 32, AdmissionMemoryPercent: 25, StreamReservationKiB: 96}
	l, err := n.Admission(32<<20, false)
	if err != nil || l.Enabled || l.BufferedRequestBytes != 256<<20 || l.BufferedRequestSource != LimitFromDefault || l.RelayStreams != 0 || l.MemoryPercent != 0 || l.OverShare {
		t.Fatalf("disabled must retain legacy sizing: %+v %v", l, err)
	}
	l, err = (Network{}).Admission(0, true)
	if err != nil || !l.Enabled || l.BufferedRequestBytes != 256<<20 || l.RelayBufferBytes != 256<<20 || l.RelayStreams != 2048 || l.MemoryPercent != 50 || l.StreamReservationBytes != 80<<10 {
		t.Fatalf("unknown-memory defaults: %+v %v", l, err)
	}
	if l.BufferedRequestSource != LimitFromDefault || l.RelayBufferSource != LimitFromDefault || l.RelayStreamsSource != LimitFromDefault || l.MemoryPercentSource != LimitFromDefault || l.StreamReservationSource != LimitFromDefault {
		t.Fatalf("default provenance: %+v", l)
	}
}

func TestRelayAdmissionMemoryFloorsAndExactMiB(t *testing.T) {
	for _, tc := range []struct{ memory, body, relay int64 }{
		{48 << 20, 8, 16}, {50 << 20, 9, 16}, {62 << 20, 15, 16}, {64 << 20, 16, 16},
		{384 << 20, 96, 96}, {1024 << 20, 256, 256}, {8192 << 20, 256, 3840},
		{(49 << 20) + 17, 8, 16},
	} {
		l, err := (Network{}).Admission(tc.memory, true)
		if err != nil || l.BufferedRequestBytes != tc.body<<20 || l.RelayBufferBytes != tc.relay<<20 || l.OverShare {
			t.Fatalf("memory %d: %+v %v", tc.memory, l, err)
		}
		if l.BufferedRequestSource != LimitFromMemory || l.RelayBufferSource != LimitFromMemory || l.RelayStreamsSource != LimitFromMemory {
			t.Fatalf("derived provenance: %+v", l)
		}
	}
	for _, memory := range []int64{1, 32 << 20, (48 << 20) - 1} {
		if _, err := (Network{}).Admission(memory, true); err == nil {
			t.Fatalf("fully automatic tiny memory %d accepted", memory)
		}
	}
	if l, err := (Network{AdmissionMemoryPercent: 100}).Admission(math.MaxInt64, true); err != nil || l.BufferedRequestBytes != 256<<20 || l.RelayBufferBytes != 65536<<20 || l.RelayStreams != 100000 || l.OverShare {
		t.Fatalf("large memory overflow: %+v %v", l, err)
	}
}

func TestRelayAdmissionExplicitBudgetsAndSources(t *testing.T) {
	for _, tc := range []struct {
		n           Network
		body, relay int64
		over        bool
	}{
		{Network{MaxBufferedRequestMiB: 64}, 64, 128, false},
		{Network{MaxRelayBufferMiB: 32}, 160, 32, false},
		{Network{MaxBufferedRequestMiB: 256}, 256, 16, true},
		{Network{MaxRelayBufferMiB: 256}, 8, 256, true},
		{Network{MaxBufferedRequestMiB: 32, MaxRelayBufferMiB: 64}, 32, 64, false},
	} {
		l, err := tc.n.Admission(384<<20, true)
		if err != nil || l.BufferedRequestBytes != tc.body<<20 || l.RelayBufferBytes != tc.relay<<20 || l.OverShare != tc.over {
			t.Fatalf("explicit budgets %+v: %+v %v", tc.n, l, err)
		}
		if tc.n.MaxBufferedRequestMiB > 0 && l.BufferedRequestSource != LimitFromYAML || tc.n.MaxRelayBufferMiB > 0 && l.RelayBufferSource != LimitFromYAML {
			t.Fatalf("explicit provenance: %+v", l)
		}
	}
	l, err := (Network{AdmissionMemoryPercent: 50, StreamReservationKiB: 80, MaxRelayStreams: 10}).Admission(384<<20, true)
	if err != nil || l.MemoryPercentSource != LimitFromYAML || l.StreamReservationSource != LimitFromYAML || l.RelayStreamsSource != LimitFromYAML || l.RelayStreams != 10 {
		t.Fatalf("explicit defaults retain YAML provenance: %+v %v", l, err)
	}
	l, err = (Network{MaxBufferedRequestMiB: 8}).Admission(32<<20, true)
	if err != nil || !l.OverShare || l.BufferedRequestBytes != 8<<20 || l.RelayBufferBytes != 16<<20 {
		t.Fatalf("explicit input wins even under small share: %+v %v", l, err)
	}
}

func TestRelayAdmissionPoolHeadroomAndReservation(t *testing.T) {
	for _, memory := range []int64{0, 384 << 20} {
		for _, pool := range []int{1, 512, 520, 2560} {
			l, err := (Network{MaxConnectionsPerHost: pool}).Admission(memory, true)
			if err != nil || l.RelayStreams > max(pool-512, 0) || l.RelayStreams < 0 {
				t.Fatalf("pool %d memory %d: %+v %v", pool, memory, l, err)
			}
			if pool <= 512 && (l.RelayStreams != 0 || l.RelayStreamsSource != LimitFromMemory) {
				t.Fatalf("no pool headroom must not force one stream: %+v", l)
			}
		}
	}
	l, err := (Network{MaxConnectionsPerHost: 512, MaxRelayStreams: 10}).Admission(384<<20, true)
	if err != nil || l.RelayStreams != 10 || !l.OverPoolHeadroom || l.RelayStreamsSource != LimitFromYAML {
		t.Fatalf("explicit multiplexed count wins with warning: %+v %v", l, err)
	}
	l, err = (Network{StreamReservationKiB: 160}).Admission(384<<20, true)
	if err != nil || l.RelayStreams != int((96<<20)/(160<<10)) || l.StreamReservationBytes != 160<<10 {
		t.Fatalf("configured stream reservation is functional: %+v %v", l, err)
	}
}

func TestRelayAdmissionFieldValidationAndBootFlag(t *testing.T) {
	for _, n := range []Network{{MaxRelayStreams: -1}, {MaxRelayStreams: 100001}, {MaxRelayBufferMiB: 15}, {MaxRelayBufferMiB: 65537}, {AdmissionMemoryPercent: -1}, {AdmissionMemoryPercent: 101}, {StreamReservationKiB: 79}, {StreamReservationKiB: 65537}} {
		if err := (&Config{Network: n}).ValidateNetwork(); err == nil {
			t.Fatalf("invalid latent setting accepted: %+v", n)
		}
		if _, err := n.Admission(384<<20, false); err == nil {
			t.Fatalf("invalid programmatic setting silently accepted: %+v", n)
		}
	}
	if !KnownFeature("stream_admission") || RuntimeMutableFeature("stream_admission") {
		t.Fatal("stream admission must be a registered rollout flag")
	}
}

func TestAdmissionRegistryKeepsExistingPoolBoundaryAndZeroHeadroom(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, pool := range []int{0, 10000} {
			if _, err := (Network{MaxConnectionsPerHost: pool}).Admission(0, enabled); err != nil {
				t.Fatal("existing pool boundary refused", err)
			}
		}
		for _, pool := range []int{-1, 10001} {
			if _, err := (Network{MaxConnectionsPerHost: pool}).Admission(0, enabled); err == nil {
				t.Fatal("outside pool boundary accepted")
			}
		}
	}
	l, err := (Network{MaxConnectionsPerHost: 512}).Admission(512<<20, true)
	if err != nil || l.RelayStreams != 0 || l.RelayStreamsSource != "derived" || l.BufferedRequestBytes != 128<<20 || l.RelayBufferBytes != 128<<20 {
		t.Fatal("shared definitions changed derived zero/headroom")
	}
	if (Network{}).InflightLimit() != 512 || (Network{}).BufferedRequestBytes() != 256<<20 {
		t.Fatal("legacy consumers lost fixed defaults")
	}
}
