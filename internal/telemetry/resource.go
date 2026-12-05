package telemetry

import "sync/atomic"

// The resource identity of every exported signal:
// service.name, and service.version and deployment.environment.name when
// they are known. It is set once at startup, before the exporters run,
// and read by each send; a test that never sets it exports the service
// name alone.

// serviceName is the fixed service.name of the gateway's signals.
const serviceName = "m7gtw"

var resourceAttrs atomic.Pointer[[]attribute]

// SetResource records the resource identity. An empty version or
// environment leaves its attribute out. deployment.environment is written
// next to deployment.environment.name: the older name is what several
// backends still read to tag a service.
func SetResource(version, environment string) {
	attrs := []attribute{{Key: "service.name", Value: anyValue{StringValue: serviceName}}}
	if version != "" {
		attrs = append(attrs, attribute{Key: "service.version", Value: anyValue{StringValue: version}})
	}
	if environment != "" {
		attrs = append(attrs, attribute{Key: "deployment.environment.name", Value: anyValue{StringValue: environment}}, attribute{Key: "deployment.environment", Value: anyValue{StringValue: environment}})
	}
	resourceAttrs.Store(&attrs)
}

// consoleBase is the console address of gateway.console.url, set once at
// startup; empty exports no link.
var consoleBase atomic.Pointer[string]

// SetConsoleURL records the console's address, without a trailing slash.
func SetConsoleURL(base string) { consoleBase.Store(&base) }

// consoleLink is the trace view of a span: <base>/#/traces/<trace>?span=<span>.
func consoleLink(trace, span string) string {
	p := consoleBase.Load()
	if p == nil || *p == "" || trace == "" {
		return ""
	}
	link := *p + "/#/traces/" + trace
	if span != "" {
		link += "?span=" + span
	}
	return link
}

func resourceAttributes() []attribute {
	if p := resourceAttrs.Load(); p != nil {
		return *p
	}
	return []attribute{{Key: "service.name", Value: anyValue{StringValue: serviceName}}}
}

// ResourcePairs is the resource identity as key and value pairs, for an
// exporter outside this package (log destinations).
func ResourcePairs() [][2]string {
	attrs := resourceAttributes()
	out := make([][2]string, len(attrs))
	for i, a := range attrs {
		out[i] = [2]string{a.Key, a.Value.StringValue}
	}
	return out
}
