package telemetry

import "sync/atomic"

// The resource identity of every exported signal: service.name,
// service.instance.id, and service.version, deployment.environment.name and
// the Kubernetes pod and namespace when they are known. It is set once at
// startup, before the exporters run, and read by each send; a test that
// never sets it exports the service name alone.

// serviceName is the fixed service.name of the gateway's signals.
const serviceName = "m7gtw"

var resourceAttrs atomic.Pointer[[]attribute]

// Resource is the identity SetResource records; an empty field leaves its
// attribute out.
type Resource struct {
	Version, Environment string
	// InstanceID is service.instance.id, unique per replica: without it
	// the cumulative series two replicas push carry the same resource and
	// a backend merges them into one.
	InstanceID string
	// PodName and Namespace are k8s.pod.name and k8s.namespace.name.
	PodName, Namespace string
}

// SetResource records the resource identity. deployment.environment is
// written next to deployment.environment.name: the older name is what
// several backends still read to tag a service.
func SetResource(r Resource) {
	attrs := []attribute{{Key: "service.name", Value: anyValue{StringValue: serviceName}}}
	add := func(key, value string) {
		if value != "" {
			attrs = append(attrs, attribute{Key: key, Value: anyValue{StringValue: value}})
		}
	}
	add("service.instance.id", r.InstanceID)
	add("service.version", r.Version)
	add("deployment.environment.name", r.Environment)
	add("deployment.environment", r.Environment)
	add("k8s.pod.name", r.PodName)
	add("k8s.namespace.name", r.Namespace)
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
