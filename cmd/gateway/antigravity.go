package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// gateway antigravity: the local forwarder of the Antigravity CLI (agy)
// signed in to the person's own Google plan (subscription passthrough, the
// antigravity profile). agy cannot add a header of its own, so it is
// pointed at this forwarder through CLOUD_CODE_URL, the variable agy reads
// for its Code Assist host (read in the 1.5.26 release; Google does not
// document it). The forwarder runs on the person's machine, listens on
// 127.0.0.1 only, under a random path, and sends each of agy's calls to the
// gateway's /code-assist/ route with the gateway key and the Code Assist
// host added; agy's own Google sign-in stays in Authorization, untouched,
// and is never stored, logged or printed. agy itself is not modified: it is
// started from the PATH with the person's arguments.
//
//	M7GTW_GATEWAY_URL      the gateway's address, else ~/.config/m7gtw/gateway-url
//	M7GTW_ANTIGRAVITY_KEY  the gateway key, else ~/.config/m7gtw/antigravity-key
//	                       (never an argument or part of a URL). Not the
//	                       M7GTW_GATEWAY_KEY and gateway-key of the Codex
//	                       setup: each client keeps its own key and scopes.
//	CLOUD_CODE_URL     when set, the Google host agy would have used
//
// Exit: agy's own status; 1 when the gateway or agy cannot be used; 2 usage.

const antigravityUsage = `usage: gateway antigravity [--serve | -- <agy arguments>]
  (none)              start the local forwarder, then agy through it
  -- <arguments>      the same, passing the arguments to agy
  --serve             only the forwarder: print the CLOUD_CODE_URL for an agy started elsewhere
environment: M7GTW_GATEWAY_URL (else ~/.config/m7gtw/gateway-url),
             M7GTW_ANTIGRAVITY_KEY (else ~/.config/m7gtw/antigravity-key),
             CLOUD_CODE_URL (the Google host agy would use; default the daily host)
`

func validAntigravityArguments(args []string) bool {
	return len(args) == 1 || len(args) == 2 && args[1] == "--serve" || len(args) >= 2 && args[1] == "--"
}

const (
	// agyDefaultHost is the Code Assist host agy calls when CLOUD_CODE_URL
	// is unset (1.5.26).
	agyDefaultHost = "daily-cloudcode-pa.googleapis.com"
	// maxForwardedBody bounds one call's body: a long conversation with its
	// tool results, far below what a model takes.
	maxForwardedBody = 16 << 20
	// maxForwardedCalls bounds the calls in flight; agy makes a few at once.
	maxForwardedCalls = 16
	// antigravityProbeOperation is the operation the command polls, with no
	// credential, to learn before agy starts whether the route is on.
	antigravityProbeOperation = "m7gtw-route-check"
	antigravityKeyVariable    = "M7GTW_ANTIGRAVITY_KEY"
	// codexKeyVariable is the key the Codex setup exports in every login
	// shell; agy has no use for it either.
	codexKeyVariable       = "M7GTW_GATEWAY_KEY"
	antigravityURLVariable = "M7GTW_GATEWAY_URL"
)

// The two calls agy makes, as the gateway's route takes them.
var (
	forwardedMethod    = lazyregexp.New(`^/v1internal:[A-Za-z][A-Za-z0-9]{0,63}$`)
	forwardedOperation = lazyregexp.New(`^/v1internal/operations/[A-Za-z0-9_-]{1,128}$`)
)

type antigravitySettings struct {
	// gateway is the gateway's address without a trailing slash.
	gateway string
	key     string
	// host is the Code Assist host the gateway relays to.
	host string
	// log receives the forwarder's failures; stderr when nil.
	log io.Writer
}

// homeDir is the person's home, from the environment the command was given.
func homeDir(getenv func(string) string) string {
	if runtime.GOOS == "windows" {
		return getenv("USERPROFILE")
	}
	return getenv("HOME")
}

// settingsFile reads one line of ~/.config/m7gtw/<name>; "" when absent.
// A file other users can read is refused, as a key must not be.
func settingsFile(home, name string, private bool) (string, error) {
	if home == "" {
		return "", nil
	}
	path := filepath.Join(home, ".config", "m7gtw", name)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("cannot read %s", path)
	}
	if private && runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s can be read by other users; run chmod 600 on it", path)
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- a fixed file under the person's own home
	if err != nil || len(raw) > 4096 {
		return "", fmt.Errorf("cannot read %s", path)
	}
	return strings.TrimSpace(string(raw)), nil
}

func readAntigravitySettings(getenv func(string) string) (antigravitySettings, error) {
	home := homeDir(getenv)
	var s antigravitySettings
	raw := strings.TrimSpace(getenv(antigravityURLVariable))
	if raw == "" {
		var err error
		if raw, err = settingsFile(home, "gateway-url", false); err != nil {
			return s, err
		}
	}
	if raw == "" {
		return s, fmt.Errorf("set %s to the gateway's address, or run the console's \"Connect a coding client\" command for Antigravity", antigravityURLVariable)
	}
	gateway, err := forwarderGatewayURL(raw)
	if err != nil {
		return s, err
	}
	key := getenv(antigravityKeyVariable)
	if key == "" {
		if key, err = settingsFile(home, "antigravity-key", true); err != nil {
			return s, err
		}
	}
	if key == "" {
		return s, fmt.Errorf("set %s to your gateway key, or run the console's \"Connect a coding client\" command for Antigravity", antigravityKeyVariable)
	}
	if len(key) > 1024 || strings.IndexFunc(key, func(r rune) bool { return r <= ' ' || r > '~' }) >= 0 {
		return s, errors.New("the gateway key holds a space or a character a key never has")
	}
	host, err := codeAssistHostFor(getenv("CLOUD_CODE_URL"))
	if err != nil {
		return s, err
	}
	return antigravitySettings{gateway: gateway, key: key, host: host}, nil
}

// forwarderGatewayURL accepts an https address, or plain http to this
// machine only: the key and the person's Google sign-in travel in it.
func forwarderGatewayURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return "", fmt.Errorf("%s must be the gateway's https address, such as https://gateway.example.com", antigravityURLVariable)
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("%s must be the gateway's address alone, with no user, query or fragment", antigravityURLVariable)
	}
	if u.Scheme == "http" && !loopbackHost(u.Hostname()) {
		return "", fmt.Errorf("%s must use https: plain http would send your key and Google sign-in unencrypted", antigravityURLVariable)
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+u.EscapedPath(), "/"), nil
}

func loopbackHost(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// codeAssistHostFor is the Google host agy would have called: the one its
// CLOUD_CODE_URL names, or its default. Any other value is refused, since
// the gateway relays to Google's two production hosts only.
func codeAssistHostFor(value string) (string, error) {
	profile, _ := config.SubscriptionProfileFor("code_assist")
	value = strings.TrimRight(strings.TrimSpace(value), "/")
	if value == "" {
		return agyDefaultHost, nil
	}
	for _, host := range profile.Hosts {
		if strings.EqualFold(value, "https://"+host) {
			return host, nil
		}
	}
	return "", fmt.Errorf("CLOUD_CODE_URL is %q; the gateway relays to https://%s only. Unset it to use agy's default", value, strings.Join(profile.Hosts, " or https://"))
}

// codeAssistForwarder is the loopback server agy calls.
type codeAssistForwarder struct {
	settings antigravitySettings
	prefix   string
	listener net.Listener
	server   *http.Server
	client   *http.Client
	slots    chan struct{}
	headers  []string
	hostName string
}

func startCodeAssistForwarder(s antigravitySettings) (*codeAssistForwarder, error) {
	if s.log == nil {
		s.log = os.Stderr
	}
	random := make([]byte, 24)
	if _, err := rand.Read(random); err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("cannot listen on 127.0.0.1: %w", err)
	}
	profile, _ := config.SubscriptionProfileFor("code_assist")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSHandshakeTimeout = 10 * time.Second
	transport.ResponseHeaderTimeout = 5 * time.Minute
	// The answer's bytes go to agy as the gateway sent them, event by event.
	transport.DisableCompression = true
	f := &codeAssistForwarder{
		settings: s,
		prefix:   "/" + base64.RawURLEncoding.EncodeToString(random),
		listener: listener,
		client: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		slots:    make(chan struct{}, maxForwardedCalls),
		headers:  profile.RequestHeaders,
		hostName: profile.HostHeader,
	}
	f.server = &http.Server{
		Handler:           f,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    64 << 10,
		// A malformed call from another program is not the person's concern.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	go func() { _ = f.server.Serve(listener) }()
	return f, nil
}

func (f *codeAssistForwarder) port() string {
	return strconv.Itoa(f.listener.Addr().(*net.TCPAddr).Port)
}

// URL is the CLOUD_CODE_URL agy is given.
func (f *codeAssistForwarder) URL() string {
	return "http://127.0.0.1:" + f.port() + f.prefix
}

func (f *codeAssistForwarder) Close() {
	_ = f.server.Close()
	f.client.CloseIdleConnections()
}

// googleError answers in the shape agy reads Google's errors in, so the
// message reaches the person.
func googleError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	// gateway:problem-policy the forwarder's own refusals of a local call; the one failure it owns (the gateway out of reach) is logged by its caller
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": status, "message": "m7gtw forwarder: " + message}})
}

func (f *codeAssistForwarder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Another program on this machine, or a web page through DNS
	// rebinding, does not know the path, does not name 127.0.0.1 with this
	// port, or sends an Origin.
	if r.Host != "127.0.0.1:"+f.port() || len(r.Header.Values("Origin")) > 0 {
		googleError(w, 403, "only the Antigravity CLI on this machine may call this address")
		return
	}
	escaped := r.URL.EscapedPath()
	ok := len(escaped) >= len(f.prefix) && subtle.ConstantTimeCompare([]byte(escaped[:len(f.prefix)]), []byte(f.prefix)) == 1
	rest := ""
	if ok {
		rest = escaped[len(f.prefix):]
	}
	query := r.URL.RawQuery
	switch {
	case !ok:
	case r.Method == http.MethodPost && forwardedMethod.MatchString(rest) && (query == "" || query == "alt=sse"):
	case r.Method == http.MethodGet && forwardedOperation.MatchString(rest) && query == "":
	default:
		ok = false
	}
	if !ok {
		googleError(w, 404, "not a Code Assist call this forwarder relays")
		return
	}
	authorization := r.Header.Values("Authorization")
	if len(authorization) != 1 || len(authorization[0]) < 8 || !strings.EqualFold(authorization[0][:7], "bearer ") {
		googleError(w, 401, "sign in to Antigravity first: the call carries no Google sign-in")
		return
	}
	if r.ContentLength > maxForwardedBody {
		googleError(w, 413, "the call's body is larger than the forwarder relays")
		return
	}
	select {
	case f.slots <- struct{}{}:
		defer func() { <-f.slots }()
	default:
		googleError(w, 503, "too many calls at once")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxForwardedBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			googleError(w, 413, "the call's body is larger than the forwarder relays")
			return
		}
		googleError(w, 400, "the call's body could not be read")
		return
	}
	target := f.settings.gateway + "/code-assist" + rest
	if query != "" {
		target += "?" + query
	}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, target, bytes.NewReader(body)) // #nosec G704 -- the person's own gateway address from the settings; the path and query are the Code Assist calls matched above
	if err != nil {
		googleError(w, 500, "the call could not be built")
		return
	}
	for _, name := range f.headers {
		for _, value := range r.Header.Values(name) {
			out.Header.Add(name, value)
		}
	}
	if out.Header.Get("User-Agent") == "" {
		// Go would name itself; the gateway's recognition reads agy's.
		out.Header["User-Agent"] = []string{""}
	}
	out.Header.Set("Authorization", authorization[0])
	out.Header.Set(config.GatewayKeyHeader, f.settings.key)
	out.Header.Set(f.hostName, f.settings.host)
	resp, err := f.client.Do(out) // #nosec G704 -- the request built above, to the person's own gateway address
	if err != nil {
		if r.Context().Err() == nil {
			// The error names the gateway's address, never a credential:
			// they travel in headers.
			fmt.Fprintf(f.settings.log, "m7gtw antigravity: could not reach the gateway: %v\n", err)
		}
		googleError(w, 502, "could not reach the gateway")
		return
	}
	defer resp.Body.Close()
	for _, name := range []string{"Content-Type", "Retry-After", "X-Request-Id"} {
		if value := resp.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	// gateway:problem-logged the gateway's own status, relayed to agy as sent; the gateway logged the cause
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	buffer := make([]byte, 32<<10)
	for {
		n, readErr := resp.Body.Read(buffer)
		if n > 0 {
			if _, err := w.Write(buffer[:n]); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if errors.Is(readErr, io.EOF) {
			return
		}
		if readErr != nil {
			// A cut in the middle of the answer must reach agy as a cut,
			// not as a complete answer: abort the response.
			panic(http.ErrAbortHandler)
		}
	}
}

// checkCodeAssistRoute asks the gateway, with no key and no sign-in,
// whether its Code Assist route is on, so that a route left off is said
// here and not as a failure inside agy.
func checkCodeAssistRoute(ctx context.Context, f *codeAssistForwarder) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.settings.gateway+"/code-assist/v1internal/operations/"+antigravityProbeOperation, nil)
	if err != nil {
		return err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach the gateway at %s: %w", f.settings.gateway, err)
	}
	defer resp.Body.Close()
	var problem struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&problem)
	switch {
	case resp.StatusCode == http.StatusNotFound && problem.Error.Code == "feature_disabled":
		return errors.New("the gateway's Code Assist route is off: its administrator turns on the subscription_passthrough and google_code_assist features")
	case (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) && problem.Error.Code != "":
		// The route is there and wants a key and a sign-in, as it should.
		return nil
	case resp.StatusCode == http.StatusNotFound:
		return errors.New("the gateway has no Code Assist route: it is older than this command, or the address is not the gateway's")
	}
	return fmt.Errorf("the address answered %d, not as the gateway's Code Assist route does: check %s", resp.StatusCode, antigravityURLVariable)
}

// signalExitCode is the shell's status for agy ended by a signal: 128+n.
func signalExitCode(exit *exec.ExitError) int {
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return 1
}

// agyEnvironment is the person's environment for agy, CLOUD_CODE_URL
// pointing at the forwarder and without a gateway key.
func agyEnvironment(environ []string, local string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(name, "CLOUD_CODE_URL") || strings.EqualFold(name, antigravityKeyVariable) || strings.EqualFold(name, codexKeyVariable) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "CLOUD_CODE_URL="+local)
}

// serveForwarder runs the forwarder alone, for an agy the person starts
// elsewhere (an editor, another terminal), until a stop signal.
func serveForwarder(f *codeAssistForwarder, stdout io.Writer, signals <-chan os.Signal) int {
	fmt.Fprintf(stdout, "CLOUD_CODE_URL=%s\n", f.URL())
	fmt.Fprintf(stdout, "Start agy with that variable, in another terminal:\n  macOS/Linux:  CLOUD_CODE_URL='%s' agy\n  PowerShell:   $env:CLOUD_CODE_URL='%s'; agy\nThe forwarder relays agy's calls to %s until you press Ctrl+C.\n", f.URL(), f.URL(), f.settings.gateway)
	<-signals
	return 0
}

func antigravity(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	settings, err := readAntigravitySettings(getenv)
	if err != nil {
		fmt.Fprintln(stderr, "m7gtw antigravity:", err)
		return 2
	}
	settings.log = stderr
	f, err := startCodeAssistForwarder(settings)
	if err != nil {
		fmt.Fprintln(stderr, "m7gtw antigravity:", err)
		return 1
	}
	defer f.Close()
	if err := checkCodeAssistRoute(context.Background(), f); err != nil {
		fmt.Fprintln(stderr, "m7gtw antigravity:", err)
		return 1
	}
	signals := make(chan os.Signal, 4)
	// Handled, not ignored: an ignored signal would stay ignored in agy.
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(signals)
	if len(args) == 2 && args[1] == "--serve" {
		return serveForwarder(f, stdout, signals)
	}
	path, err := exec.LookPath("agy")
	if err != nil {
		fmt.Fprintln(stderr, "m7gtw antigravity: Install the Antigravity CLI (agy) and make sure it is on your PATH: https://antigravity.google/docs/cli")
		return 1
	}
	var agyArgs []string
	if len(args) > 2 {
		agyArgs = args[2:]
	}
	fmt.Fprintf(stderr, "m7gtw: starting agy through %s with your own Google sign-in.\n", settings.gateway)
	cmd := exec.Command(path, agyArgs...) // #nosec G204 G702 -- agy from the person's PATH, with the arguments the person typed
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = agyEnvironment(os.Environ(), f.URL())
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(stderr, "m7gtw antigravity: could not start agy:", err)
		return 1
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case sig := <-signals:
			// Ctrl+C and Ctrl+\ reach agy from the terminal itself; a
			// stop or hangup sent to this command alone is passed on.
			if sig != os.Interrupt && sig != syscall.SIGQUIT && runtime.GOOS != "windows" {
				_ = cmd.Process.Signal(sig)
			}
		case err := <-done:
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				if code := exit.ExitCode(); code >= 0 {
					return code
				}
				// Ended by a signal: the shell's 128+n.
				return signalExitCode(exit)
			}
			if err != nil {
				return 1
			}
			return 0
		}
	}
}
