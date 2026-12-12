//go:build linux || darwin

// denynet runs a command with outbound network denied, loopback excepted,
// so the hermetic gate's Go tests can reach neither the internet nor the
// local network (AGENTS.md rule 4). The gate's Go-round scripts build it and,
// with --deny-network, run each whole go test command (or each test binary
// they built) inside it; the command's children inherit the denial.
//
// On macOS the command runs under sandbox-exec with a profile that refuses
// every outbound connection except to loopback and Unix sockets (the
// system resolver's socket excepted, so public names do not resolve). On
// Linux it runs in a new user and network namespace that holds only an
// up loopback; the owned fixture's services, published on the host's
// loopback, are relayed into it through Unix sockets, one per loopback
// endpoint a GATEWAY_TEST_ variable names. Elsewhere it refuses to run.
//
// `denynet -prove` shows on this host, before a Go round trusts the
// wrapper, that a wrapped child reaches loopback and the owned services but
// is refused a public address and a public name.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The documentation ranges (RFC 5737, RFC 3849) never belong to a real
// host: a wrapped dial to them must be refused, never left to time out.
const (
	publicIPv4 = "192.0.2.1:9"
	publicIPv6 = "[2001:db8::1]:9"
	publicName = "example.com"
	probeWait  = 3 * time.Second
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "-from-fd":
			if runtime.GOOS != "linux" {
				fmt.Fprintln(os.Stderr, "denynet: descriptor launch requires Linux")
				os.Exit(1)
			}
			inherited := os.NewFile(3, "denynet executable")
			named, err := os.Stat("/proc/self/exe")
			opened, statErr := inherited.Stat()
			if err != nil || statErr != nil || !os.SameFile(named, opened) {
				fmt.Fprintln(os.Stderr, "denynet: inherited descriptor does not identify this executable")
				os.Exit(1)
			}
			if err := inherited.Close(); err != nil {
				fmt.Fprintln(os.Stderr, "denynet:", err)
				os.Exit(1)
			}
			args = args[1:]
		case "-workdir":
			if len(args) < 3 || !filepath.IsAbs(args[1]) {
				fmt.Fprintln(os.Stderr, "denynet: expected an absolute working directory and command")
				os.Exit(2)
			}
			if err := os.Chdir(args[1]); err != nil {
				fmt.Fprintln(os.Stderr, "denynet:", err)
				os.Exit(1)
			}
			args = args[2:]
		}
	}
	os.Exit(run(args, os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: denynet COMMAND [ARG...] | denynet -prove")
		return 2
	}
	// An ambient proxy on loopback would carry a test's HTTP out through
	// the one address it may reach.
	for _, name := range proxyVariables {
		os.Unsetenv(name)
		os.Unsetenv(strings.ToLower(name))
	}
	switch args[0] {
	case "-prove":
		return prove(stdout, stderr)
	case "-probe":
		return probe(stdout)
	case innerFlag:
		return inner(args[1:], stderr)
	}
	endpoints, err := serviceEndpoints(os.Environ())
	if err != nil {
		fmt.Fprintln(stderr, "denynet:", err)
		return 1
	}
	return deny(args, endpoints, stderr)
}

// proxyVariables are the proxy settings Go's and most clients' HTTP
// stacks read from the environment; the wrapper removes them.
var proxyVariables = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "FTP_PROXY", "NO_PROXY"}

// serviceEndpoints lists the loopback ports the GATEWAY_TEST_ variables
// name (a URL's host or a bare host:port), sorted and without repeats.
// Other variables, and values that are not an address, are ignored.
func serviceEndpoints(environ []string) ([]int, error) {
	seen := map[int]bool{}
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || !strings.HasPrefix(name, "GATEWAY_TEST_") || value == "" {
			continue
		}
		hostport := value
		if strings.Contains(value, "://") {
			parsed, err := url.Parse(value)
			if err != nil {
				continue
			}
			hostport = parsed.Host
		}
		host, portText, err := net.SplitHostPort(hostport)
		if err != nil {
			continue
		}
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			continue
		}
		if host != "127.0.0.1" && host != "localhost" {
			return nil, fmt.Errorf("%s names %s, which is not on loopback: the hermetic gate reaches only owned local services", name, host)
		}
		seen[port] = true
	}
	ports := make([]int, 0, len(seen))
	for port := range seen {
		ports = append(ports, port)
	}
	sort.Ints(ports)
	return ports, nil
}

// report is what a wrapped probe saw.
type report struct {
	// Loopback and each service are "ok" or the dial's error.
	Loopback  string         `json:"loopback"`
	IPv4      dialResult     `json:"ipv4"`
	IPv6      dialResult     `json:"ipv6"`
	Resolved  []string       `json:"resolved"`
	Services  map[int]string `json:"services"`
	Namespace string         `json:"namespace"`
	Proxies   []string       `json:"proxies"`
}

type dialResult struct {
	Class string `json:"class"`
	Error string `json:"error"`
}

// probe runs inside the wrapper: it dials its own loopback listener, the
// documentation addresses, the owned services, and resolves a public name.
func probe(stdout io.Writer) int {
	var result report
	result.Loopback = loopbackDial()
	result.IPv4 = classify(publicIPv4)
	result.IPv6 = classify(publicIPv6)
	result.Resolved, _ = net.LookupHost(publicName)
	result.Services = map[int]string{}
	ports, err := serviceEndpoints(os.Environ())
	if err != nil {
		result.Services[0] = err.Error()
	}
	for _, port := range ports {
		result.Services[port] = errorText(dialOnce(net.JoinHostPort("127.0.0.1", strconv.Itoa(port))))
	}
	result.Namespace = namespace()
	for _, name := range proxyVariables {
		for _, variant := range []string{name, strings.ToLower(name)} {
			if os.Getenv(variant) != "" {
				result.Proxies = append(result.Proxies, variant)
			}
		}
	}
	if json.NewEncoder(stdout).Encode(result) != nil {
		return 1
	}
	return 0
}

func loopbackDial() string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err.Error()
	}
	defer listener.Close()
	go func() {
		if conn, err := listener.Accept(); err == nil {
			conn.Close()
		}
	}()
	return errorText(dialOnce(listener.Addr().String()))
}

func dialOnce(address string) error {
	conn, err := net.DialTimeout("tcp", address, probeWait)
	if err == nil {
		conn.Close()
	}
	return err
}

func errorText(err error) string {
	if err == nil {
		return "ok"
	}
	return err.Error()
}

// classify dials address and names the outcome: "denied" when a sandbox
// refused it (EPERM, EACCES), "unreachable" when there was no route (as
// out of an isolated namespace), "timeout", "connected" or "other".
func classify(address string) dialResult {
	err := dialOnce(address)
	var netErr net.Error
	switch {
	case err == nil:
		return dialResult{Class: "connected"}
	case errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES):
		return dialResult{Class: "denied", Error: err.Error()}
	case errors.Is(err, syscall.ENETUNREACH):
		return dialResult{Class: "unreachable", Error: err.Error()}
	case errors.As(err, &netErr) && netErr.Timeout():
		return dialResult{Class: "timeout", Error: err.Error()}
	}
	return dialResult{Class: "other", Error: err.Error()}
}

// prove runs the probe through this wrapper and checks what it saw.
func prove(stdout, stderr io.Writer) int {
	self, err := ownExecutable()
	if err != nil {
		fmt.Fprintln(stderr, "denynet: cannot prove network denial:", err)
		return 1
	}
	// The controls, unwrapped: on macOS the refusal must come from the
	// sandbox, so the same dials here must not already be refused.
	controls := []dialResult{classify(publicIPv4), classify(publicIPv6)}
	output, err := capture(self, []string{self, self, "-probe"})
	if err != nil {
		fmt.Fprintln(stderr, "denynet: the wrapped probe did not run:", err)
		return 1
	}
	var seen report
	if err := json.Unmarshal(output, &seen); err != nil {
		fmt.Fprintln(stderr, "denynet: the wrapped probe answered no report")
		return 1
	}
	ports, err := serviceEndpoints(os.Environ())
	if err != nil {
		fmt.Fprintln(stderr, "denynet:", err)
		return 1
	}
	if problems := verdict(seen, controls, ports, namespace()); len(problems) != 0 {
		for _, problem := range problems {
			fmt.Fprintln(stderr, "denynet: network denial not proven:", problem)
		}
		return 1
	}
	fmt.Fprintf(stdout, "network denial proven: loopback reachable, %d owned service port(s) reachable, %s and %s refused, %s unresolved\n", len(ports), publicIPv4, publicIPv6, publicName)
	return 0
}

// verdict lists what a probe report fails to prove. parentNamespace is
// this process's network namespace (Linux), where the probe must run in
// another one and a missing route is the refusal; without namespaces
// (macOS) only the sandbox's own refusal counts, and the unwrapped controls
// must not show it already.
func verdict(seen report, controls []dialResult, ports []int, parentNamespace string) []string {
	var problems []string
	if seen.Loopback != "ok" {
		problems = append(problems, "loopback unreachable: "+seen.Loopback)
	}
	for _, check := range []struct {
		name   string
		result dialResult
	}{{publicIPv4, seen.IPv4}, {publicIPv6, seen.IPv6}} {
		refused := check.result.Class == "denied" || (parentNamespace != "" && check.result.Class == "unreachable")
		if !refused {
			problems = append(problems, fmt.Sprintf("%s was not refused (%s %s)", check.name, check.result.Class, check.result.Error))
		}
	}
	if len(seen.Resolved) != 0 {
		problems = append(problems, publicName+" resolved to "+strings.Join(seen.Resolved, ", "))
	}
	for _, port := range ports {
		if text := seen.Services[port]; text != "ok" {
			problems = append(problems, fmt.Sprintf("owned service port %d unreachable: %s", port, text))
		}
	}
	if text, ok := seen.Services[0]; ok {
		problems = append(problems, text)
	}
	if len(seen.Proxies) != 0 {
		problems = append(problems, "proxy variables reached the command: "+strings.Join(seen.Proxies, ", "))
	}
	if parentNamespace != "" && seen.Namespace == parentNamespace {
		problems = append(problems, "the probe ran in this process's network namespace")
	}
	if parentNamespace == "" {
		for _, control := range controls {
			if control.Class == "denied" {
				problems = append(problems, "an unwrapped control was refused too, so the refusal proves nothing: "+control.Error)
			}
		}
	}
	return problems
}

// exitStatus maps a finished child to this process's status, as a shell
// does: its own code, or 128 plus the signal that ended it.
func exitStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

// capture runs path with argv and returns its standard output; its
// standard error passes through.
func capture(path string, argv []string) ([]byte, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	process, err := os.StartProcess(path, argv, &os.ProcAttr{Env: os.Environ(), Files: []*os.File{nil, writer, os.Stderr}})
	writer.Close()
	if err != nil {
		return nil, err
	}
	output, readErr := io.ReadAll(reader)
	state, err := process.Wait()
	if err != nil {
		return nil, err
	}
	if readErr != nil {
		return nil, readErr
	}
	if !state.Success() {
		return output, fmt.Errorf("exit status %d", exitStatus(state))
	}
	return output, nil
}
