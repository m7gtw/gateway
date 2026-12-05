package config

import "errors"

type loggingBoot struct {
	originKnown, captured bool
	level, source         string
}

// CaptureLevel records the threshold actually passed to the owned main JSON
// handler. It never infers the configuration of an injected/custom logger.
func (l Logging) CaptureLevel(actual string) (Logging, error) {
	want := l.EffectiveLevel()
	if actual != want || !validLoggingLevel(actual) {
		return Logging{}, errors.New("logging startup level differs from applied configuration")
	}
	source := "default"
	if l.Level != "" {
		source = "yaml"
	}
	l.boot.captured, l.boot.level, l.boot.source = l.boot.originKnown, actual, source
	return l, nil
}

// Settings is a one-row safe startup projection. JSON is the shipped main's
// fixed format, not another parameter or a claim about custom factory loggers.
func (l Logging) Settings() []BootSetting {
	row := BootSetting{Key: "logging.level", Group: "logging", Default: applicationPolicies[loggingLevelPolicy].fallback, RestartRequired: true}
	if l.boot.captured {
		value, source := l.boot.level, l.boot.source
		row.Value, row.Source = &value, &source
	}
	return []BootSetting{row}
}

// ValidateLoggingLevel accepts only the existing canonical minimum severities.
func ValidateLoggingLevel(level string) error {
	if !validLoggingLevel(level) {
		return errors.New("logging level must be info, warn or error")
	}
	return nil
}

// WithRuntimeLevel changes the effective selector without rewriting YAML or
// the immutable observed-at-startup row. An empty level removes the selector.
func (l Logging) WithRuntimeLevel(level string) (Logging, error) {
	if level != "" {
		if err := ValidateLoggingLevel(level); err != nil {
			return Logging{}, err
		}
	}
	l.runtimeLevel = level
	return l, nil
}
func (l Logging) RuntimeOverride() *string {
	if l.runtimeLevel == "" {
		return nil
	}
	value := l.runtimeLevel
	return &value
}
func (l Logging) EffectiveSource() *string {
	if l.runtimeLevel != "" {
		source := "console"
		return &source
	}
	if !l.boot.originKnown {
		return nil
	}
	source := "default"
	if l.Level != "" {
		source = "yaml"
	}
	return &source
}
