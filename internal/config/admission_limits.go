package config

import "errors"

const (
	LimitFromYAML    = "yaml"
	LimitFromMemory  = "derived"
	LimitFromDefault = "default"
)

// AdmissionLimits is the immutable admission snapshot applied before listening.
// It accounts for retained input and explicitly reserved relay buffers, not a
// hard RSS limit. Relay fields are unused when Enabled is false.
type AdmissionLimits struct {
	Enabled                                   bool
	BufferedRequestBytes                      int64
	RelayStreams                              int
	RelayBufferBytes                          int64
	MemoryPercent                             int
	StreamReservationBytes                    int64
	BufferedRequestSource, RelayStreamsSource string
	RelayBufferSource, MemoryPercentSource    string
	StreamReservationSource                   string
	MemoryLimit                               int64
	OverShare, OverPoolHeadroom               bool
}

// Admission resolves one boot snapshot. Positive operator values always win;
// raw zero means automatic/default, so explicit default values retain YAML
// provenance. The disabled feature preserves the complete legacy input budget.
func (n Network) Admission(memoryLimit int64, enabled bool) (AdmissionLimits, error) {
	if err := n.validateRelaySettings(); err != nil {
		return AdmissionLimits{}, err
	}
	if !validAdmissionPolicy(admissionInflightParameter, n.MaxInflightRequests) || !validAdmissionPolicy(admissionBodyParameter, n.MaxBufferedRequestMiB) || !validIntegerApplied(networkMaxConnectionsParameter, n.MaxConnectionsPerHost) {
		return AdmissionLimits{}, errors.New("network admission request or connection limits are invalid")
	}
	l := AdmissionLimits{Enabled: enabled, MemoryLimit: max(memoryLimit, 0)}
	bodySpec, relaySpec := admissionParameters[admissionBodyParameter], admissionParameters[admissionRelayBufferParameter]
	minBufferedRequestMiB, minRelayBufferMiB := int64(bodySpec.minimum), int64(relaySpec.minimum)
	defaultBufferedRequestMiB, defaultRelayBufferMiB, maxRelayBufferMiB := int64(bodySpec.fallback), int64(relaySpec.fallback), int64(relaySpec.maximum)
	if !enabled {
		l.BufferedRequestBytes = n.BufferedRequestBytes()
		l.BufferedRequestSource = configuredSource(n.MaxBufferedRequestMiB)
		return l, nil
	}
	l.MemoryPercent = admissionFallback(admissionPercentParameter, n.AdmissionMemoryPercent)
	l.MemoryPercentSource = configuredSource(n.AdmissionMemoryPercent)
	reserve := admissionFallback(admissionReserveParameter, n.StreamReservationKiB)
	l.StreamReservationBytes = int64(reserve) << 10
	l.StreamReservationSource = configuredSource(n.StreamReservationKiB)
	derive := l.MemoryLimit > 0
	// Divide before multiplying: even a maximal int64 memory input cannot
	// overflow. Budgets are MiB aligned, exactly as exposed by the API.
	share := ((l.MemoryLimit/100)*int64(l.MemoryPercent) + (l.MemoryLimit%100)*int64(l.MemoryPercent)/100) >> 20
	if derive && n.MaxBufferedRequestMiB == 0 && n.MaxRelayBufferMiB == 0 && share < minBufferedRequestMiB+minRelayBufferMiB {
		return AdmissionLimits{}, errors.New("network.admission_memory_percent leaves less than 24 MiB for automatic admission budgets")
	}
	var body, relay int64
	switch {
	case n.MaxBufferedRequestMiB > 0:
		body, l.BufferedRequestSource = int64(n.MaxBufferedRequestMiB), LimitFromYAML
	case derive:
		if n.MaxRelayBufferMiB > 0 {
			body = clampAdmissionMiB(share-int64(n.MaxRelayBufferMiB), minBufferedRequestMiB, defaultBufferedRequestMiB)
		} else {
			// Leave at least 16 MiB for relays even in the 24-31 MiB
			// share interval, where a naive equal split would oversubscribe.
			body = min(clampAdmissionMiB(share/2, minBufferedRequestMiB, defaultBufferedRequestMiB), share-minRelayBufferMiB)
		}
		l.BufferedRequestSource = LimitFromMemory
	default:
		body, l.BufferedRequestSource = defaultBufferedRequestMiB, LimitFromDefault
	}
	switch {
	case n.MaxRelayBufferMiB > 0:
		relay, l.RelayBufferSource = int64(n.MaxRelayBufferMiB), LimitFromYAML
	case derive:
		relay, l.RelayBufferSource = clampAdmissionMiB(share-body, minRelayBufferMiB, maxRelayBufferMiB), LimitFromMemory
	default:
		relay, l.RelayBufferSource = defaultRelayBufferMiB, LimitFromDefault
	}
	l.BufferedRequestBytes, l.RelayBufferBytes = body<<20, relay<<20
	if n.MaxRelayStreams > 0 {
		l.RelayStreams, l.RelayStreamsSource = n.MaxRelayStreams, LimitFromYAML
	} else if derive {
		l.RelayStreams = int(min(l.RelayBufferBytes/l.StreamReservationBytes, int64(admissionParameters[admissionRelayCountParameter].maximum)))
		l.RelayStreamsSource = LimitFromMemory
	} else {
		l.RelayStreams, l.RelayStreamsSource = admissionParameters[admissionRelayCountParameter].fallback, LimitFromDefault
	}
	if n.MaxConnectionsPerHost > 0 {
		// This conservative default leaves headroom for HTTP/1.1 requests;
		// an operator may explicitly size multiplexed HTTP/2 differently.
		spare := max(n.MaxConnectionsPerHost-n.InflightLimit(), 0)
		if n.MaxRelayStreams == 0 && l.RelayStreams > spare {
			l.RelayStreams, l.RelayStreamsSource = spare, LimitFromMemory
		}
		l.OverPoolHeadroom = l.RelayStreams > spare
	}
	l.OverShare = derive && body+relay > share
	return l, nil
}

func configuredSource(raw int) string {
	if raw != 0 {
		return LimitFromYAML
	}
	return LimitFromDefault
}

func clampAdmissionMiB(value, lo, hi int64) int64 { return min(max(value, lo), hi) }
