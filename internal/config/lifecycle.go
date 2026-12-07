package config

import (
	"fmt"
	"time"

	"go.yaml.in/yaml/v3"
)

// LifecycleDuration preserves the YAML scalar kind for the two lifecycle
// durations. Numeric YAML spellings must not be coerced differently by native
// decoding and deployment renderers. Omitted/null fields retain their default.
type LifecycleDuration string

func (d *LifecycleDuration) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return fmt.Errorf("lifecycle durations must be YAML strings")
	}
	*d = LifecycleDuration(node.Value)
	return nil
}

// LifecycleConfig is boot-only. Raw values retain explicit-default and zero
// provenance; the captured pair is copied by value through control snapshots.
type LifecycleConfig struct {
	DrainDelay      LifecycleDuration `yaml:"drain_delay"`
	ShutdownTimeout LifecycleDuration `yaml:"shutdown_timeout"`
	boot            lifecycleBoot
}

type lifecycleBoot struct {
	captured bool
	values   [2]time.Duration
	sources  [2]string
	defaults [2]time.Duration
}

// KubernetesDrainDelay is the drain_delay default inside a Kubernetes Pod.
// Endpoint removal reaches every node's kube-proxy on its own schedule: on a
// three-zone GKE cluster a terminating Pod kept receiving new connections
// for up to about 3.5 s after SIGTERM, so the 2 s default closed the
// listener on some of them (refused connections), and 10 s left none.
// Outside Kubernetes nothing propagates, and a longer delay only slows a stop.
const KubernetesDrainDelay = 10 * time.Second

// kubernetesHostVariable is set by the kubelet in every container, service
// links or not, so it identifies a Pod without any operator setting.
const kubernetesHostVariable = "KUBERNETES_SERVICE_HOST"

// LifecycleDefaults returns the drain and shutdown defaults for the process
// environment: the drain default rises to KubernetesDrainDelay in a Pod.
func LifecycleDefaults(getenv func(string) string) LifecycleLimits {
	limits := LifecycleLimits{durationParameters[lifecycleDrainParameter].fallback, durationParameters[lifecycleShutdownParameter].fallback}
	if getenv != nil && getenv(kubernetesHostVariable) != "" {
		limits.DrainDelay = KubernetesDrainDelay
	}
	return limits
}

type LifecycleLimits struct{ DrainDelay, ShutdownTimeout time.Duration }

func parseLifecycleDuration(i int, raw string) (time.Duration, error) {
	return parseParameterDuration(lifecycleParameterIDs[i], raw)
}

func (l LifecycleConfig) Validate() error {
	for i, raw := range []string{string(l.DrainDelay), string(l.ShutdownTimeout)} {
		if _, err := parseLifecycleDuration(i, raw); err != nil {
			return err
		}
	}
	return nil
}

func (l LifecycleConfig) Capture(getenv func(string) string) (LifecycleConfig, error) {
	if err := l.Validate(); err != nil {
		return LifecycleConfig{}, err
	}
	var capture lifecycleBoot
	capture.captured = true
	defaults := LifecycleDefaults(getenv)
	capture.defaults = [2]time.Duration{defaults.DrainDelay, defaults.ShutdownTimeout}
	for i, raw := range []string{string(l.DrainDelay), string(l.ShutdownTimeout)} {
		capture.values[i], _ = parseLifecycleDuration(i, raw)
		capture.sources[i] = "default"
		if raw == "" {
			capture.values[i] = capture.defaults[i]
		} else {
			capture.sources[i] = "yaml"
		}
		if getenv != nil {
			if override := getenv(durationParameters[lifecycleParameterIDs[i]].environment); override != "" {
				d, err := parseLifecycleDuration(i, override)
				if err != nil {
					return LifecycleConfig{}, err
				}
				capture.values[i], capture.sources[i] = d, "environment"
			}
		}
	}
	l.boot = capture
	return l, nil
}

func (l LifecycleConfig) Applied() (LifecycleLimits, bool) {
	return LifecycleLimits{l.boot.values[0], l.boot.values[1]}, l.boot.captured
}

func (l LifecycleConfig) Settings() []BootSetting {
	rows := make([]BootSetting, 2)
	for i, id := range lifecycleParameterIDs {
		b := durationParameters[id]
		rows[i] = BootSetting{Key: b.key, Group: b.group, Default: httpDurationString(b.fallback), RestartRequired: true}
		if l.boot.captured {
			rows[i].Default = httpDurationString(l.boot.defaults[i])
			value, source := httpDurationString(l.boot.values[i]), l.boot.sources[i]
			rows[i].Value, rows[i].Source = &value, &source
		}
	}
	return rows
}
