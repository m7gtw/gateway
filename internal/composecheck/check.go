// Package composecheck finds misconfigurations in the Compose files the
// project ships. Trivy, the gate's configuration scanner, has no
// Compose checks, so these rules are explicit here: each one names a setting
// that widens what a container can reach on its host, and an accepted finding
// lives in .compose-exceptions.yaml with its statement, an exact count per
// file and service, and a stale entry failing.
//
// The check reads the files as Compose does without an environment. In a
// path, port, image or environment value a ${NAME:-default} is its default;
// a ${NAME:?message}, a ${NAME} and a ${NAME:+value} (which applies only
// when the variable is set) are values the operator supplies, which a rule
// never takes as safe. The settings that decide privilege (privileged, the
// namespace modes, read_only, cap_add, cap_drop, security_opt, devices,
// device_cgroup_rules) are read only as fixed text: any interpolation there
// is an operator-supplied value.
//
// The rules (Rules holds the reason of each):
//   - privileged: privileged is true or not a fixed false.
//   - host-namespace: network_mode, pid, ipc, uts, userns_mode or cgroup is
//     host or not fixed.
//   - container-engine-socket: a mount of an engine socket, or of a host
//     directory that holds one (/, /var, /run, /var/run, /run/containerd,
//     /run/user/N, ~/.docker...), even read-only; and a host path the
//     operator supplies, which may be one.
//   - writable-host-mount: a host path mounted without read-only; a named
//     volume whose driver_opts bind a host directory (o: bind) is a host path.
//   - read-only-root-filesystem, capability-added, capabilities-not-dropped,
//     no-new-privileges.
//   - security-profile-disabled: seccomp, AppArmor or systempaths
//     unconfined, label=disable, or an unconfined SELinux type
//     (label=type:spc_t, label=type:unconfined_t).
//   - host-device: devices or device_cgroup_rules.
//   - published-port-not-loopback.
//   - secret-in-environment: a secret-named variable with a literal value or
//     default, or any variable whose URL carries a literal password
//     (postgres://user:password@host).
//   - image-not-pinned.
package composecheck

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Rule identifiers, as the exceptions file names them.
const (
	RulePrivileged        = "privileged"
	RuleHostNamespace     = "host-namespace"
	RuleEngineSocket      = "container-engine-socket"
	RuleWritableHostMount = "writable-host-mount"
	RuleReadOnlyRoot      = "read-only-root-filesystem"
	RuleCapabilityAdded   = "capability-added"
	RuleCapabilitiesKept  = "capabilities-not-dropped"
	RuleNoNewPrivileges   = "no-new-privileges"
	RuleProfileDisabled   = "security-profile-disabled"
	RuleHostDevice        = "host-device"
	RulePublishedPort     = "published-port-not-loopback"
	RuleSecretLiteral     = "secret-in-environment"
	RuleImageNotPinned    = "image-not-pinned"
)

// Rules is every rule, each with the reason it exists.
var Rules = map[string]string{
	RulePrivileged:        "privileged: true gives the container every capability and the host's devices",
	RuleHostNamespace:     "network_mode, pid, ipc, uts, userns_mode or cgroup set to host shares that host namespace",
	RuleEngineSocket:      "a container engine socket (docker, containerd, podman, CRI-O), or a host directory that holds one (/, /var, /run...), mounted into a container controls the host even read-only; an operator-supplied host path may be one",
	RuleWritableHostMount: "a host path (a bind, or a named volume whose driver_opts bind a host directory) mounted without read-only lets the container change files on the host",
	RuleReadOnlyRoot:      "read_only: true is missing; the shipped services run with a read-only root filesystem and tmpfs where they write",
	RuleCapabilityAdded:   "cap_add grants a Linux capability beyond the engine's default set",
	RuleCapabilitiesKept:  "cap_drop does not drop ALL, so the engine's default capabilities stay",
	RuleNoNewPrivileges:   "security_opt lacks no-new-privileges:true, so a setuid binary can raise privileges",
	RuleProfileDisabled:   "security_opt turns off seccomp, AppArmor or SELinux labelling, or runs the container as an unconfined SELinux type",
	RuleHostDevice:        "devices or device_cgroup_rules expose host devices",
	RulePublishedPort:     "a published port is bound to every interface; the documented Compose stacks listen on loopback only",
	RuleSecretLiteral:     "a secret-named variable, or the password of a URL in any variable, has a literal value (or literal default) in the file instead of coming from the environment or an env file",
	RuleImageNotPinned:    "the image is not pinned by @sha256 digest",
}

// Finding is one rule violation in one service.
type Finding struct {
	Rule    string `json:"rule"`
	Path    string `json:"path"`
	Service string `json:"service"`
	Detail  string `json:"detail"`
}

// Key is the exceptions file's name for the finding's place: path#service.
func (f Finding) Key() string { return f.Path + "#" + f.Service }

func (f Finding) String() string {
	return fmt.Sprintf("%s: service %s: %s: %s (%s)", f.Path, f.Service, f.Rule, f.Detail, Rules[f.Rule])
}

var composeName = lazyregexp.New(`^([A-Za-z0-9_-][A-Za-z0-9_.-]*\.)?(docker-)?compose([.-][A-Za-z0-9_-]+)*\.(ya?ml|json)$`)

// IsComposeFile reports whether a file name is one Compose loads by default
// or one of the usual -f names: compose.yaml, compose.external.yaml,
// docker-compose.override.yml, docker-compose-prod.yml, prod.compose.yaml,
// and the same in JSON (compose.json), which Compose reads as YAML.
func IsComposeFile(name string) bool { return composeName.MatchString(path.Base(name)) }

// Select keeps the Compose files of a project file inventory (paths
// relative to root, NUL-separated, as git ls-files -z prints them): the
// caller lists the tracked and untracked-but-not-ignored files, because this
// package never starts a process (internal/deploytest). A listed file that is
// gone from the working tree is skipped.
func Select(root string, inventory []byte) []string {
	seen := map[string]bool{}
	var files []string
	for _, name := range strings.Split(string(inventory), "\x00") {
		if name == "" || seen[name] || strings.Contains("/"+name, "/node_modules/") || !IsComposeFile(name) {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(name))); err != nil {
			continue
		}
		seen[name] = true
		files = append(files, name)
	}
	sort.Strings(files)
	return files
}

// hostVolume is a top-level named volume whose local driver options bind a
// host directory: Compose mounts it as that directory.
type hostVolume struct {
	device       string
	deviceKnown  bool
	readOnly     bool
	optionsKnown bool
}

// CheckFile applies every rule to one Compose document. name is the path the
// findings carry.
func CheckFile(name string, data []byte) ([]Finding, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: not valid YAML: %w", name, err)
	}
	if doc == nil {
		return nil, fmt.Errorf("%s: empty Compose file", name)
	}
	services, ok := doc["services"].(map[string]any)
	if !ok || len(services) == 0 {
		return nil, fmt.Errorf("%s: no services mapping", name)
	}
	volumes := map[string]*hostVolume{}
	if declared, ok := doc["volumes"].(map[string]any); ok {
		for v, spec := range declared {
			volumes[v] = declaredHostVolume(spec)
		}
	}
	names := make([]string, 0, len(services))
	for s := range services {
		names = append(names, s)
	}
	sort.Strings(names)
	var findings []Finding
	for _, service := range names {
		spec, ok := services[service].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: service %s is not a mapping", name, service)
		}
		c := checker{path: name, service: service, spec: spec, volumes: volumes}
		c.run()
		findings = append(findings, c.findings...)
	}
	return findings, nil
}

// declaredHostVolume returns the host directory a named volume binds, or nil
// for an ordinary volume. driver_opts {type: none, o: bind, device: DIR} is
// the local driver's bind mount; options the check cannot read (an
// interpolated o or type) are not proven to be anything else.
func declaredHostVolume(spec any) *hostVolume {
	m, _ := spec.(map[string]any)
	opts, ok := m["driver_opts"].(map[string]any)
	if !ok {
		return nil
	}
	o, oKnown := fixedScalar(opts["o"])
	_, typeKnown := fixedScalar(opts["type"])
	v := &hostVolume{optionsKnown: oKnown && typeKnown}
	bind := false
	for _, option := range strings.Split(o, ",") {
		switch strings.TrimSpace(option) {
		case "bind", "rbind":
			bind = true
		case "ro":
			v.readOnly = true
		}
	}
	if !bind && v.optionsKnown {
		return nil
	}
	v.device, v.deviceKnown = scalar(opts["device"])
	return v
}

type checker struct {
	path, service string
	spec          map[string]any
	volumes       map[string]*hostVolume
	findings      []Finding
}

func (c *checker) add(rule, format string, args ...any) {
	c.findings = append(c.findings, Finding{Rule: rule, Path: c.path, Service: c.service, Detail: fmt.Sprintf(format, args...)})
}

func (c *checker) run() {
	if b, known := fixedBool(c.spec["privileged"]); b || !known {
		c.add(RulePrivileged, "privileged is %v", c.spec["privileged"])
	}
	for _, key := range []string{"network_mode", "pid", "ipc", "uts", "userns_mode", "cgroup"} {
		if raw, ok := c.spec[key]; ok {
			v, known := fixedScalar(raw)
			if !known || v == "host" {
				c.add(RuleHostNamespace, "%s is %q", key, fmt.Sprint(raw))
			}
		}
	}
	if b, known := fixedBool(c.spec["read_only"]); !b || !known {
		c.add(RuleReadOnlyRoot, "read_only is not true")
	}
	if adds, known := fixedList(c.spec["cap_add"]); len(adds) > 0 || !known {
		c.add(RuleCapabilityAdded, "cap_add %v", c.spec["cap_add"])
	}
	if drops, known := fixedList(c.spec["cap_drop"]); !known || !containsFold(drops, "ALL") {
		c.add(RuleCapabilitiesKept, "cap_drop lacks a fixed ALL")
	}
	c.securityOptRules()
	if devices, known := fixedList(c.spec["devices"]); len(devices) > 0 || !known {
		c.add(RuleHostDevice, "devices %v", c.spec["devices"])
	}
	if rules, known := fixedList(c.spec["device_cgroup_rules"]); len(rules) > 0 || !known {
		c.add(RuleHostDevice, "device_cgroup_rules %v", c.spec["device_cgroup_rules"])
	}
	c.volumeRules()
	c.portRules()
	c.environmentRules("environment", c.spec["environment"])
	if build, ok := c.spec["build"].(map[string]any); ok {
		c.environmentRules("build.args", build["args"])
	}
	c.imageRule()
}

// securityOptRules: no-new-privileges must be set, and no option may turn a
// confinement off. An interpolated option could be any of them.
func (c *checker) securityOptRules() {
	raw := c.spec["security_opt"]
	items, ok := raw.([]any)
	if raw != nil && !ok {
		c.add(RuleProfileDisabled, "security_opt %v is not a list of fixed options", raw)
	}
	noNew := false
	for _, item := range items {
		opt, known := fixedScalar(item)
		if !known {
			c.add(RuleProfileDisabled, "security_opt %v is operator-supplied", item)
			continue
		}
		o := strings.ToLower(strings.ReplaceAll(opt, "=", ":"))
		switch {
		case o == "no-new-privileges" || o == "no-new-privileges:true":
			noNew = true
		case o == "seccomp:unconfined", o == "apparmor:unconfined", o == "label:disable", o == "systempaths:unconfined":
			c.add(RuleProfileDisabled, "security_opt %s", opt)
		case strings.HasPrefix(o, "label:type:") && unconfinedSELinuxType(strings.TrimPrefix(o, "label:type:")):
			c.add(RuleProfileDisabled, "security_opt %s runs the container unconfined by SELinux", opt)
		}
	}
	if !noNew {
		c.add(RuleNoNewPrivileges, "security_opt lacks no-new-privileges:true")
	}
}

// unconfinedSELinuxType: spc_t (the "super privileged container" type) and
// the unconfined domains are not confined by the SELinux policy at all.
func unconfinedSELinuxType(t string) bool {
	return t == "spc_t" || strings.Contains(t, "unconfined")
}

// volumeRules: engine sockets and the directories that hold them anywhere,
// and host paths that are not read-only. A source naming a top-level volume
// is a named volume, unless that volume binds a host directory.
func (c *checker) volumeRules() {
	raw, ok := c.spec["volumes"].([]any)
	if !ok {
		return
	}
	for _, entry := range raw {
		var source, target string
		var sourceKnown, bind, readOnly bool
		switch v := entry.(type) {
		case string:
			parts := splitVolume(v)
			if len(parts) == 1 {
				continue // anonymous volume
			}
			source, sourceKnown = resolve(parts[0])
			target, _ = resolve(parts[1])
			if len(parts) > 2 {
				for _, o := range strings.Split(parts[2], ",") {
					if o == "ro" || o == "readonly" {
						readOnly = true
					}
				}
			}
			_, named := c.volumes[source]
			bind = !sourceKnown || !named
		case map[string]any:
			// The mount's type and read_only decide what it exposes: fixed
			// text only, as for the other privilege settings.
			kind, _ := fixedScalar(v["type"])
			source, sourceKnown = scalar(v["source"])
			target, _ = scalar(v["target"])
			readOnly, _ = fixedBool(v["read_only"])
			switch kind {
			case "bind", "npipe":
				bind = true
			case "volume", "tmpfs", "image", "cluster":
				bind = false
			default:
				bind = true // unknown or interpolated type: not proven safe
			}
		default:
			c.add(RuleWritableHostMount, "volume entry of unsupported form")
			continue
		}
		if !bind && sourceKnown {
			if hv := c.volumes[source]; hv != nil {
				// A named volume that binds a host directory: that directory.
				name := source
				bind, readOnly = true, readOnly || (hv.readOnly && hv.optionsKnown)
				source, sourceKnown = hv.device, hv.deviceKnown && hv.optionsKnown
				target = target + " (volume " + name + ")"
			}
		}
		shown := source
		if !sourceKnown {
			shown = "an operator-supplied path"
		}
		if (sourceKnown && reachesEngineSocket(source)) || (bind && !sourceKnown) {
			c.add(RuleEngineSocket, "host path %s -> %s can reach a container engine socket", shown, target)
		}
		if bind && !readOnly {
			c.add(RuleWritableHostMount, "host path %s -> %s is writable", shown, target)
		}
	}
}

// splitVolume splits the short syntax SOURCE:TARGET[:MODE], keeping
// interpolations whole (their defaults may hold colons).
func splitVolume(v string) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(v); i++ {
		switch {
		case v[i] == '$' && i+1 < len(v) && v[i+1] == '{':
			depth++
			i++
		case v[i] == '}' && depth > 0:
			depth--
		case v[i] == ':' && depth == 0:
			parts = append(parts, v[start:i])
			start = i + 1
		}
	}
	return append(parts, v[start:])
}

var engineSocket = lazyregexp.New(`(^|/)(docker|containerd|podman|crio|cri-dockerd)\.sock$`)

// socketLocations are where the container engines put their sockets (a *
// is one path segment: a user ID or a machine name). A mount of any of
// these directories' ancestors reaches the socket.
var socketLocations = []string{
	"/var/run/docker.sock", "/run/docker.sock",
	"/var/run/containerd/containerd.sock", "/run/containerd/containerd.sock",
	"/var/run/podman/podman.sock", "/run/podman/podman.sock",
	"/var/run/crio/crio.sock", "/run/crio/crio.sock",
	"/var/run/cri-dockerd.sock", "/run/cri-dockerd.sock",
	"/run/user/*/docker.sock", "/run/user/*/podman/podman.sock",
	"~/.docker/run/docker.sock", "~/.orbstack/run/docker.sock", "~/.colima/*/docker.sock",
	"/home/*/.docker/run/docker.sock", "/Users/*/.docker/run/docker.sock", "/Users/*/.orbstack/run/docker.sock",
}

// reachesEngineSocket: a container engine's socket or named pipe, or a
// directory that holds one (the host root included).
func reachesEngineSocket(source string) bool {
	if engineSocket.MatchString(strings.TrimRight(source, "/")) ||
		strings.EqualFold(source, `\\.\pipe\docker_engine`) || strings.EqualFold(source, `//./pipe/docker_engine`) {
		return true
	}
	if !strings.HasPrefix(source, "/") && source != "~" && !strings.HasPrefix(source, "~/") {
		return false // relative to the project directory
	}
	p := path.Clean(source)
	if p == "/" {
		return true
	}
	segments := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for _, location := range socketLocations {
		want := strings.Split(strings.TrimPrefix(location, "/"), "/")
		if len(segments) > len(want) {
			continue
		}
		match := true
		for i, s := range segments {
			if want[i] != "*" && want[i] != s {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// portRules: every published port must name a loopback host address.
func (c *checker) portRules() {
	raw, ok := c.spec["ports"].([]any)
	if !ok {
		return
	}
	for _, entry := range raw {
		switch v := entry.(type) {
		case map[string]any:
			if _, published := v["published"]; !published {
				c.add(RulePublishedPort, "target %v is published on a random port of every interface", v["target"])
				continue
			}
			ip, known := scalar(v["host_ip"])
			if !known || !loopback(ip) {
				c.add(RulePublishedPort, "target %v is published on host_ip %q", v["target"], ip)
			}
		default:
			text, known := scalar(v)
			if !known {
				c.add(RulePublishedPort, "port %v depends on operator-supplied values", v)
				continue
			}
			ip, ok := hostIP(text)
			if !ok || !loopback(ip) {
				c.add(RulePublishedPort, "port %q is published on every interface", text)
			}
		}
	}
}

// hostIP returns the host address of a short-syntax port, if it has one:
// [IP:][HOST:]CONTAINER[/PROTOCOL], with an IPv6 address in brackets.
func hostIP(port string) (string, bool) {
	port, _, _ = strings.Cut(port, "/")
	if strings.HasPrefix(port, "[") {
		end := strings.Index(port, "]")
		if end < 0 {
			return "", false
		}
		return port[1:end], true
	}
	parts := strings.Split(port, ":")
	if len(parts) != 3 {
		return "", false
	}
	return parts[0], true
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

var secretName = lazyregexp.New(`(?i)(^|_)(PASSWORD|PASSWD|PASS|SECRET|TOKEN|API_?KEY|PRIVATE_?KEY|CREDENTIALS?|ACCESS_?KEY)(_|$)`)
var notSecretSuffix = lazyregexp.New(`(?i)_(FILE|ENV|PATH|DIR|URL_ENV|KEY_ENV)$`)

// urlUserinfo finds the userinfo of each URL in a value whose
// interpolations are masked (maskInterpolations).
var urlUserinfo = lazyregexp.New(`(?i)[a-z][a-z0-9+.-]*://([^/?#@\s]*)@`)

// environmentRules: a secret-named variable may only take its value from the
// environment (an interpolation without a literal default) or an env file,
// and so may the password of a URL in any variable.
func (c *checker) environmentRules(where string, raw any) {
	check := func(key string, value any, present bool) {
		if !present || value == nil {
			return
		}
		text, isString := value.(string)
		if secretName.MatchString(key) && !notSecretSuffix.MatchString(key) {
			if !isString {
				c.add(RuleSecretLiteral, "%s %s has a literal value", where, key)
				return
			}
			if literalText(text) {
				c.add(RuleSecretLiteral, "%s %s has a literal value or default", where, key)
				return
			}
		}
		if isString && literalURLPassword(text) {
			c.add(RuleSecretLiteral, "%s %s has a URL with a literal password", where, key)
		}
	}
	switch env := raw.(type) {
	case map[string]any:
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			check(k, env[k], true)
		}
	case []any:
		for _, item := range env {
			s, _ := item.(string)
			k, v, present := strings.Cut(s, "=")
			check(k, v, present)
		}
	}
}

// interpolated marks, in a masked value, text that comes from the
// environment.
const interpolated = '\x00'

// literalURLPassword reports whether a URL in the value carries a password
// of its own: scheme://user:password@host with password text (or a literal
// default) in the file.
func literalURLPassword(s string) bool {
	for _, m := range urlUserinfo.FindAllStringSubmatch(maskInterpolations(s), -1) {
		if _, password, ok := strings.Cut(m[1], ":"); ok && strings.Trim(password, string(interpolated)) != "" {
			return true
		}
	}
	return false
}

// maskInterpolations replaces each interpolation by its literal default, or
// by the interpolated mark when the environment supplies the text.
func maskInterpolations(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '$' && i+1 < len(s) && s[i+1] == '$':
			b.WriteByte('$')
			i++
		case s[i] == '$' && i+1 < len(s) && s[i+1] == '{':
			end := closing(s, i+2)
			if end < 0 {
				return s
			}
			value, _, err := expression(s[i+2 : end])
			if err != nil {
				return s
			}
			b.WriteByte(interpolated)
			b.WriteString(value)
			i = end
		case s[i] == '$' && i+1 < len(s) && (s[i+1] == '_' || isLetter(s[i+1])):
			j := i + 1
			for j < len(s) && (s[j] == '_' || isLetter(s[j]) || (s[j] >= '0' && s[j] <= '9')) {
				j++
			}
			b.WriteByte(interpolated)
			i = j - 1
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// imageRule: an image must carry a digest. A service with only build has no
// image to pull; its base images are the Dockerfile's (check-pinned-deps.py).
func (c *checker) imageRule() {
	raw, ok := c.spec["image"]
	if !ok {
		return
	}
	image, known := scalar(raw)
	if !known {
		c.add(RuleImageNotPinned, "image %v is operator-supplied without a pinned default", raw)
		return
	}
	if !pinnedImage.MatchString(image) {
		c.add(RuleImageNotPinned, "image %s", image)
	}
}

var pinnedImage = lazyregexp.New(`@sha256:[0-9a-f]{64}$`)

func containsFold(items []string, want string) bool {
	for _, item := range items {
		if strings.EqualFold(item, want) {
			return true
		}
	}
	return false
}

// hasInterpolation reports whether a value takes text from the environment
// (a $$ is a literal dollar).
func hasInterpolation(s string) bool {
	for i := 0; i+1 < len(s); i++ {
		if s[i] != '$' {
			continue
		}
		if s[i+1] == '$' {
			i++
			continue
		}
		if s[i+1] == '{' || s[i+1] == '_' || isLetter(s[i+1]) {
			return true
		}
	}
	return false
}

// fixedScalar is scalar for the settings that decide privilege: any
// interpolation, a default included, is an operator-supplied value.
func fixedScalar(raw any) (string, bool) {
	if s, ok := raw.(string); ok && hasInterpolation(s) {
		return s, false
	}
	return scalar(raw)
}

func fixedBool(raw any) (value, known bool) {
	if s, ok := raw.(string); ok && hasInterpolation(s) {
		return false, false
	}
	return boolValue(raw)
}

// fixedList reads a list of fixed scalars; known is false when the value is
// not a list (an interpolated string, say) or an item is not fixed.
func fixedList(raw any) ([]string, bool) {
	if raw == nil {
		return nil, true
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(items))
	known := true
	for _, item := range items {
		v, k := fixedScalar(item)
		known = known && k
		out = append(out, v)
	}
	return out, known
}

// scalar renders a YAML scalar as Compose does, resolving interpolation.
func scalar(raw any) (string, bool) {
	switch v := raw.(type) {
	case nil:
		return "", true
	case string:
		return resolve(v)
	case bool, int, int64, uint64, float64:
		return fmt.Sprint(v), true
	default:
		return "", false
	}
}

func boolValue(raw any) (value, known bool) {
	switch v := raw.(type) {
	case nil:
		return false, true
	case bool:
		return v, true
	case string:
		s, known := resolve(v)
		if !known {
			return false, false
		}
		switch strings.ToLower(s) {
		case "true", "yes", "on", "1":
			return true, true
		case "false", "no", "off", "0", "":
			return false, true
		}
	}
	return false, false
}

var errUnterminated = errors.New("unterminated interpolation")

// resolve interpolates as Compose does with no environment set. known is
// false when the value depends on the environment: a variable without a
// default (${NAME}, $NAME, ${NAME:?message}, ${NAME?message}) or one whose
// text applies only when it is set (${NAME:+value}, ${NAME+value}).
func resolve(s string) (string, bool) {
	out, known, err := interpolate(s)
	if err != nil {
		return s, false
	}
	return out, known
}

func interpolate(s string) (string, bool, error) {
	var b strings.Builder
	known := true
	for i := 0; i < len(s); i++ {
		if s[i] != '$' {
			b.WriteByte(s[i])
			continue
		}
		if i+1 >= len(s) {
			b.WriteByte('$')
			continue
		}
		switch next := s[i+1]; {
		case next == '$':
			b.WriteByte('$')
			i++
		case next == '{':
			end := closing(s, i+2)
			if end < 0 {
				return "", false, errUnterminated
			}
			value, k, err := expression(s[i+2 : end])
			if err != nil {
				return "", false, err
			}
			known = known && k
			b.WriteString(value)
			i = end
		case next == '_' || isLetter(next):
			j := i + 1
			for j < len(s) && (s[j] == '_' || isLetter(s[j]) || (s[j] >= '0' && s[j] <= '9')) {
				j++
			}
			known = false
			i = j - 1
		default:
			b.WriteByte('$')
		}
	}
	return b.String(), known, nil
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func closing(s string, from int) int {
	depth := 1
	for i := from; i < len(s); i++ {
		switch {
		case s[i] == '$' && i+1 < len(s) && s[i+1] == '{':
			depth++
			i++
		case s[i] == '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// expression evaluates the inside of ${...} with no environment set. The
// value of :+ and + is their argument, which applies only when the variable
// is set: never known, and literal text in the file.
func expression(e string) (string, bool, error) {
	for _, op := range []string{":-", ":?", ":+", "-", "?", "+"} {
		name, arg, found := strings.Cut(e, op)
		if !found || strings.ContainsAny(name, ":-?+") {
			continue
		}
		switch op {
		case ":-", "-":
			return interpolate(arg)
		case ":?", "?":
			return "", false, nil
		default:
			value, _, err := interpolate(arg)
			return value, false, err
		}
	}
	return "", false, nil
}

// literalText reports whether a value holds text of its own: anything
// besides interpolations, or a non-empty default inside one.
func literalText(s string) bool {
	outside, defaults := splitLiteral(s)
	return strings.TrimSpace(outside) != "" || defaults
}

func splitLiteral(s string) (string, bool) {
	var b strings.Builder
	defaults := false
	for i := 0; i < len(s); i++ {
		if s[i] == '$' && i+1 < len(s) && s[i+1] == '{' {
			end := closing(s, i+2)
			if end < 0 {
				return s, false
			}
			value, _, err := expression(s[i+2 : end])
			if err != nil || value != "" {
				defaults = true
			}
			i = end
			continue
		}
		if s[i] == '$' && i+1 < len(s) && (s[i+1] == '_' || isLetter(s[i+1])) {
			j := i + 1
			for j < len(s) && (s[j] == '_' || isLetter(s[j]) || (s[j] >= '0' && s[j] <= '9')) {
				j++
			}
			i = j - 1
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String(), defaults
}
