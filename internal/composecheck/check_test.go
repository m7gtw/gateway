package composecheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// hardened is a service every rule accepts; each case below breaks one thing.
const hardened = `
services:
  app:
    image: example.test/app:1.0@sha256:` + digest + `
    read_only: true
    cap_drop: [ALL]
    security_opt: [no-new-privileges:true]
    ports: ["127.0.0.1:${APP_PORT:-8080}:8080"]
    environment:
      APP_PASSWORD: ${APP_PASSWORD:?set it}
    volumes:
      - data:/var/lib/app
      - ./config.yaml:/etc/app/config.yaml:ro
volumes:
  data: {}
`

const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func rules(t *testing.T, doc string) []string {
	t.Helper()
	findings, err := CheckFile("compose.yaml", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, f := range findings {
		if f.Path != "compose.yaml" || f.Service != "app" || f.Detail == "" {
			t.Fatalf("finding lacks its place: %+v", f)
		}
		out = append(out, f.Rule)
	}
	sort.Strings(out)
	return out
}

func TestHardenedServicePasses(t *testing.T) {
	if got := rules(t, hardened); len(got) != 0 {
		t.Fatalf("hardened service reported %v", got)
	}
}

func TestEachRuleFindsItsMisconfiguration(t *testing.T) {
	cases := []struct {
		name, old, new string
		want           []string
	}{
		{"privileged", "read_only: true", "read_only: true\n    privileged: true", []string{RulePrivileged}},
		{"privileged interpolated", "read_only: true", "read_only: true\n    privileged: ${PRIV:-true}", []string{RulePrivileged}},
		{"host network", "read_only: true", "read_only: true\n    network_mode: host", []string{RuleHostNamespace}},
		{"host pid", "read_only: true", "read_only: true\n    pid: host", []string{RuleHostNamespace}},
		{"host ipc", "read_only: true", "read_only: true\n    ipc: ${IPC:?}", []string{RuleHostNamespace}},
		{"docker socket read-only", "- data:/var/lib/app", "- /var/run/docker.sock:/var/run/docker.sock:ro", []string{RuleEngineSocket}},
		{"containerd socket long", "- data:/var/lib/app", "- {type: bind, source: /run/containerd/containerd.sock, target: /c.sock, read_only: true}", []string{RuleEngineSocket}},
		{"run directory", "- data:/var/lib/app", "- /var/run:/host-run:ro", []string{RuleEngineSocket}},
		{"writable bind", "./config.yaml:/etc/app/config.yaml:ro", "./config.yaml:/etc/app/config.yaml", []string{RuleWritableHostMount}},
		{"writable bind rw", "./config.yaml:/etc/app/config.yaml:ro", "./config.yaml:/etc/app/config.yaml:rw,z", []string{RuleWritableHostMount}},
		{"writable interpolated bind", "./config.yaml:/etc/app/config.yaml:ro", "${CONFIG:?}:/etc/app/config.yaml", []string{RuleEngineSocket, RuleWritableHostMount}},
		{"writable long bind", "- data:/var/lib/app", "- {type: bind, source: /srv, target: /srv}", []string{RuleWritableHostMount}},
		{"undeclared volume name is a path", "- data:/var/lib/app", "- other:/var/lib/app", []string{RuleWritableHostMount}},
		{"not read-only", "read_only: true", "read_only: false", []string{RuleReadOnlyRoot}},
		{"read-only missing", "read_only: true\n    ", "", []string{RuleReadOnlyRoot}},
		{"read-only operator supplied", "read_only: true", "read_only: ${RO}", []string{RuleReadOnlyRoot}},
		{"cap_add", "cap_drop: [ALL]", "cap_drop: [ALL]\n    cap_add: [NET_ADMIN]", []string{RuleCapabilityAdded}},
		{"cap_drop partial", "cap_drop: [ALL]", "cap_drop: [NET_RAW]", []string{RuleCapabilitiesKept}},
		{"no-new-privileges false", "no-new-privileges:true", "no-new-privileges:false", []string{RuleNoNewPrivileges}},
		{"seccomp off", "security_opt: [no-new-privileges:true]", "security_opt: [no-new-privileges:true, seccomp:unconfined]", []string{RuleProfileDisabled}},
		{"apparmor off", "security_opt: [no-new-privileges:true]", "security_opt: [no-new-privileges=true, apparmor=unconfined]", []string{RuleProfileDisabled}},
		{"devices", "read_only: true", "read_only: true\n    devices: [/dev/fuse]", []string{RuleHostDevice}},
		{"all interfaces", `"127.0.0.1:${APP_PORT:-8080}:8080"`, `"8080:8080"`, []string{RulePublishedPort}},
		{"explicit any address", `"127.0.0.1:${APP_PORT:-8080}:8080"`, `"0.0.0.0:8080:8080"`, []string{RulePublishedPort}},
		{"container port only", `"127.0.0.1:${APP_PORT:-8080}:8080"`, `"8080"`, []string{RulePublishedPort}},
		{"integer port", `"127.0.0.1:${APP_PORT:-8080}:8080"`, `8080`, []string{RulePublishedPort}},
		{"operator address", `"127.0.0.1:${APP_PORT:-8080}:8080"`, `"${BIND:?}:8080:8080"`, []string{RulePublishedPort}},
		{"long syntax without host_ip", `["127.0.0.1:${APP_PORT:-8080}:8080"]`, `[{target: 8080, published: "8080"}]`, []string{RulePublishedPort}},
		{"long syntax random port", `["127.0.0.1:${APP_PORT:-8080}:8080"]`, `[{target: 8080, host_ip: 127.0.0.1}]`, []string{RulePublishedPort}},
		{"literal secret", "${APP_PASSWORD:?set it}", "hunter2", []string{RuleSecretLiteral}},
		{"literal secret default", "${APP_PASSWORD:?set it}", "${APP_PASSWORD:-hunter2}", []string{RuleSecretLiteral}},
		{"secret with literal suffix", "${APP_PASSWORD:?set it}", "${APP_PASSWORD}x", []string{RuleSecretLiteral}},
		{"numeric secret", "${APP_PASSWORD:?set it}", "1234", []string{RuleSecretLiteral}},
		{"list secret", "APP_PASSWORD: ${APP_PASSWORD:?set it}", "- API_TOKEN=abc", []string{RuleSecretLiteral}},
		{"build arg secret", "read_only: true", "read_only: true\n    build: {context: ., args: {NPM_TOKEN: abc}}", []string{RuleSecretLiteral}},
		{"tag only", "@sha256:" + digest, "", []string{RuleImageNotPinned}},
		// Interpolation in the settings that decide privilege.
		{"privileged only when set", "read_only: true", "read_only: true\n    privileged: ${PRIV:+true}", []string{RulePrivileged}},
		{"privileged false by default", "read_only: true", "read_only: true\n    privileged: ${PRIV:-false}", []string{RulePrivileged}},
		{"host network only when set", "read_only: true", "read_only: true\n    network_mode: ${NET:+host}", []string{RuleHostNamespace}},
		{"network mode by default", "read_only: true", "read_only: true\n    network_mode: ${NET:-bridge}", []string{RuleHostNamespace}},
		{"read-only by default", "read_only: true", "read_only: ${RO:-true}", []string{RuleReadOnlyRoot}},
		{"cap_add interpolated string", "cap_drop: [ALL]", "cap_drop: [ALL]\n    cap_add: ${CAPS:-}", []string{RuleCapabilityAdded}},
		{"cap_drop by default", "cap_drop: [ALL]", "cap_drop: [\"${DROP:-ALL}\"]", []string{RuleCapabilitiesKept}},
		{"security_opt by default", "security_opt: [no-new-privileges:true]", "security_opt: [no-new-privileges:true, \"${OPT:-seccomp:unconfined}\"]", []string{RuleProfileDisabled}},
		{"devices interpolated", "read_only: true", "read_only: true\n    devices: [\"${DEV:-}\"]", []string{RuleHostDevice}},
		// Host directories that hold an engine socket, even read-only.
		{"host root read-only", "- data:/var/lib/app", "- /:/host:ro", []string{RuleEngineSocket}},
		{"host var read-only", "- data:/var/lib/app", "- /var:/v:ro", []string{RuleEngineSocket}},
		{"host run read-only", "- data:/var/lib/app", "- /run/:/r:ro", []string{RuleEngineSocket}},
		{"containerd directory", "- data:/var/lib/app", "- /run/containerd:/c:ro", []string{RuleEngineSocket}},
		{"rootless runtime directory", "- data:/var/lib/app", "- /run/user/1000:/r:ro", []string{RuleEngineSocket}},
		{"desktop socket directory", "- data:/var/lib/app", "- ~/.docker:/d:ro", []string{RuleEngineSocket}},
		{"home directories", "- data:/var/lib/app", "- {type: bind, source: /home, target: /h, read_only: true}", []string{RuleEngineSocket}},
		{"mount type by default", "- data:/var/lib/app", "- {type: \"${T:-volume}\", source: /srv, target: /s}", []string{RuleWritableHostMount}},
		{"mount read_only by default", "- data:/var/lib/app", "- {type: bind, source: /srv, target: /s, read_only: \"${RO:-true}\"}", []string{RuleWritableHostMount}},
		{"operator read-only bind", "- data:/var/lib/app", "- ${DIR:?set it}:/d:ro", []string{RuleEngineSocket}},
		// Named volumes that bind a host directory are host paths.
		{"bind volume writable", "  data: {}", "  data: {driver: local, driver_opts: {type: none, o: bind, device: /srv/app}}", []string{RuleWritableHostMount}},
		{"bind volume of var read-only", "  data: {}", "  data: {driver_opts: {type: none, o: \"rbind,ro\", device: /var}}", []string{RuleEngineSocket}},
		{"bind volume operator device", "  data: {}", "  data: {driver_opts: {type: none, o: bind, device: \"${DATA:?}\"}}", []string{RuleEngineSocket, RuleWritableHostMount}},
		{"volume options by default", "  data: {}", "  data: {driver_opts: {type: none, o: \"${O:-bind}\", device: /srv}}", []string{RuleEngineSocket, RuleWritableHostMount}},
		{"long syntax bind volume of the host root", "      - ./config.yaml:/etc/app/config.yaml:ro\nvolumes:\n  data: {}",
			"      - ./config.yaml:/etc/app/config.yaml:ro\n      - {type: volume, source: host, target: /h, read_only: true}\nvolumes:\n  data: {}\n  host: {driver_opts: {type: none, o: bind, device: /}}",
			[]string{RuleEngineSocket}},
		// SELinux unconfined.
		{"selinux spc_t", "security_opt: [no-new-privileges:true]", "security_opt: [no-new-privileges:true, \"label=type:spc_t\"]", []string{RuleProfileDisabled}},
		{"selinux unconfined_t", "security_opt: [no-new-privileges:true]", "security_opt: [no-new-privileges:true, \"label:type:unconfined_t\"]", []string{RuleProfileDisabled}},
		{"selinux disabled", "security_opt: [no-new-privileges:true]", "security_opt: [no-new-privileges:true, label=disable]", []string{RuleProfileDisabled}},
		// Credentials inside URLs, whatever the variable is called.
		{"url password", "APP_PASSWORD: ${APP_PASSWORD:?set it}", "DATABASE_URL: postgres://gateway:pw@db:5432/gateway", []string{RuleSecretLiteral}},
		{"url password list", "APP_PASSWORD: ${APP_PASSWORD:?set it}", "- CACHE=redis://:pw@cache:6379/0", []string{RuleSecretLiteral}},
		{"url password default", "APP_PASSWORD: ${APP_PASSWORD:?set it}", "DATABASE_URL: postgres://gateway:${PW:-pw}@db/gateway", []string{RuleSecretLiteral}},
		{"url password with operator user", "APP_PASSWORD: ${APP_PASSWORD:?set it}", "DATABASE_URL: postgres://${U:?set the user}:pw@db/gateway", []string{RuleSecretLiteral}},
		{"secret only when set", "${APP_PASSWORD:?set it}", "${APP_PASSWORD:+hunter2}", []string{RuleSecretLiteral}},
		{"default tag", "image: example.test/app:1.0@sha256:" + digest, "image: ${IMAGE:-example.test/app:1.0}", []string{RuleImageNotPinned}},
		{"operator image", "image: example.test/app:1.0@sha256:" + digest, "image: ${IMAGE:?}", []string{RuleImageNotPinned}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(hardened, tc.old) {
				t.Fatalf("case text %q not in the fixture", tc.old)
			}
			got := rules(t, strings.Replace(hardened, tc.old, tc.new, 1))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSafeVariantsPass(t *testing.T) {
	cases := []struct{ name, old, new string }{
		{"ipv6 loopback", `"127.0.0.1:${APP_PORT:-8080}:8080"`, `"[::1]:8080:8080"`},
		{"long syntax loopback", `["127.0.0.1:${APP_PORT:-8080}:8080"]`, `[{target: 8080, published: "0", host_ip: 127.0.0.1}]`},
		{"interpolated default pinned image", "image: example.test/app:1.0@sha256:" + digest, "image: ${IMAGE:-example.test/app:1.0@sha256:" + digest + "}"},
		{"empty secret default", "${APP_PASSWORD:?set it}", "${APP_PASSWORD:-}"},
		{"secret passed through", "APP_PASSWORD: ${APP_PASSWORD:?set it}", "- APP_PASSWORD"},
		{"secret file path", "APP_PASSWORD: ${APP_PASSWORD:?set it}", "APP_PASSWORD_FILE: /run/secrets/app"},
		{"not a secret name", "APP_PASSWORD: ${APP_PASSWORD:?set it}", "APP_USER: gateway"},
		{"read-only long bind", "- data:/var/lib/app", "- {type: bind, source: ./c, target: /c, read_only: true, bind: {create_host_path: false}}"},
		{"tmpfs", "- data:/var/lib/app", "- {type: tmpfs, target: /tmp}"},
		{"anonymous volume", "- data:/var/lib/app", "- /var/cache/app"},
		{"bare no-new-privileges", "no-new-privileges:true", "no-new-privileges"},
		{"read_only string", "read_only: true", `read_only: "true"`},
		{"dollar escape is literal text, not a secret name", "read_only: true", "read_only: true\n    command: [sh, -c, 'echo $$HOME']"},
		{"build only", "image: example.test/app:1.0@sha256:" + digest, "build: ."},
		{"url password from the environment", "APP_PASSWORD: ${APP_PASSWORD:?set it}", "DATABASE_URL: postgres://gateway:${PW:?set it}@db/gateway"},
		{"url without password", "APP_PASSWORD: ${APP_PASSWORD:?set it}", "DATABASE_URL: postgres://gateway@db/gateway"},
		{"url without userinfo", "APP_PASSWORD: ${APP_PASSWORD:?set it}", "OTLP: http://collector:4318/v1/logs"},
		{"network volume", "  data: {}", "  data: {driver_opts: {type: nfs, o: \"addr=10.0.0.1,rw\", device: \":/export\"}}"},
		{"read-only bind under run", "- data:/var/lib/app", "- /run/secrets/app:/s:ro"},
		{"read-only bind of a service directory", "- data:/var/lib/app", "- /srv/app/config:/c:ro"},
		{"selinux shared label", "security_opt: [no-new-privileges:true]", "security_opt: [no-new-privileges:true, label=type:container_t]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(hardened, tc.old) {
				t.Fatalf("case text %q not in the fixture", tc.old)
			}
			if got := rules(t, strings.Replace(hardened, tc.old, tc.new, 1)); len(got) != 0 {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestInterpolation(t *testing.T) {
	for in, want := range map[string]struct {
		out   string
		known bool
	}{
		"plain":                   {"plain", true},
		"${A:-x}":                 {"x", true},
		"${A-x}":                  {"x", true},
		"${A:-${B:-y}}z":          {"yz", true},
		"${A:?need a:-b}":         {"", false},
		"${A}":                    {"", false},
		"$A":                      {"", false},
		"${A:+set}":               {"set", false},
		"${A+set}":                {"set", false},
		"$$A":                     {"$A", true},
		"127.0.0.1:${P:-8080}:80": {"127.0.0.1:8080:80", true},
		"${UNTERMINATED":          {"${UNTERMINATED", false},
	} {
		out, known := resolve(in)
		if out != want.out || known != want.known {
			t.Errorf("resolve(%q) = %q, %v; want %q, %v", in, out, known, want.out, want.known)
		}
	}
}

func TestMalformedFilesAreErrorsNotPasses(t *testing.T) {
	for name, doc := range map[string]string{
		"not yaml":       "services: [",
		"empty":          "",
		"no services":    "volumes: {}\n",
		"service string": "services:\n  app: nope\n",
	} {
		if _, err := CheckFile("compose.yaml", []byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestComposeFileNames(t *testing.T) {
	for name, want := range map[string]bool{
		"compose.yaml": true, "deploy/docker/compose.external.yaml": true, "docker-compose.yml": true,
		"docker-compose.override.yml": true, "compose.yaml.bak": false, "mycompose.yaml": false, "compose.json": true,
		"docker-compose-prod.yml": true, "deploy/prod.compose.yaml": true, "dev.docker-compose.yml": true, "compose.override.json": true,
		".compose-exceptions.yaml": false, "compose.go": false, "composecheck.yaml": false, ".compose.yaml": false,
	} {
		if IsComposeFile(name) != want {
			t.Errorf("IsComposeFile(%q) != %v", name, want)
		}
	}
}

const exceptions = `
excluded:
  - path: deploy/validation/test-services/compose.yaml
    statement: Disposable test services.
rules:
  - id: image-not-pinned
    paths:
      - compose.yaml#app: 1
    statement: Built locally.
`

func TestExceptionsAreExact(t *testing.T) {
	e, err := ParseExceptions([]byte(exceptions))
	if err != nil {
		t.Fatal(err)
	}
	one := Finding{Rule: RuleImageNotPinned, Path: "compose.yaml", Service: "app", Detail: "image x"}
	res := Evaluate([]string{"compose.yaml"}, []Finding{one}, e)
	if !res.Passed() || len(res.Accepted) != 1 {
		t.Fatalf("accepted finding not accepted: %+v", res)
	}
	// One more in the same place: nothing tells the new one apart.
	res = Evaluate([]string{"compose.yaml"}, []Finding{one, one}, e)
	if res.Passed() || len(res.Unjustified) != 2 {
		t.Fatalf("an extra finding passed: %+v", res)
	}
	// Another service or another rule is not covered.
	other := one
	other.Service = "db"
	res = Evaluate([]string{"compose.yaml"}, []Finding{one, other}, e)
	if res.Passed() || len(res.Unjustified) != 1 || res.Unjustified[0].Service != "db" {
		t.Fatalf("another service passed: %+v", res)
	}
	// Fewer than accepted is stale.
	res = Evaluate([]string{"compose.yaml"}, nil, e)
	if res.Passed() || len(res.Stale) != 1 || res.Stale[0].Found != 0 {
		t.Fatalf("stale exception passed: %+v", res)
	}
}

func TestExceptionsFileIsStrict(t *testing.T) {
	for name, text := range map[string]string{
		"unknown key":         "rules: []\nextra: 1\n",
		"unknown rule":        "rules:\n  - id: nope\n    paths: [{compose.yaml#app: 1}]\n    statement: x\n",
		"no statement":        "rules:\n  - id: image-not-pinned\n    paths: [{compose.yaml#app: 1}]\n    statement: ' '\n",
		"no service":          "rules:\n  - id: image-not-pinned\n    paths: [{compose.yaml: 1}]\n    statement: x\n",
		"zero count":          "rules:\n  - id: image-not-pinned\n    paths: [{compose.yaml#app: 0}]\n    statement: x\n",
		"repeated rule":       "rules:\n  - {id: image-not-pinned, paths: [{a.yaml#s: 1}], statement: x}\n  - {id: image-not-pinned, paths: [{b.yaml#s: 1}], statement: x}\n",
		"product exclusion":   "excluded:\n  - {path: deploy/docker/compose.yaml, statement: x}\n",
		"escaping exclusion":  "excluded:\n  - {path: deploy/validation/../docker/compose.yaml, statement: x}\n",
		"directory exclusion": "excluded:\n  - {path: deploy/validation/test-services, statement: x}\n",
		"blank exclusion":     "excluded:\n  - {path: deploy/validation/x/compose.yaml, statement: ''}\n",
	} {
		if _, err := ParseExceptions([]byte(text)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRunCoversGeneratedAndStaleExclusions(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("compose.yaml", strings.Replace(hardened, "@sha256:"+digest, "", 1))
	// Not in the inventory (an ignored local override): never read.
	write("ignored/compose.yaml", "services:\n  app: {privileged: true}\n")
	write("deploy/validation/test-services/compose.yaml", "services:\n  app: {privileged: true}\n")
	write(ExceptionsFile, exceptions)
	inventory := []byte("compose.yaml\x00deploy/validation/test-services/compose.yaml\x00gone/compose.yaml\x00README.md\x00")
	res, err := Run(root, inventory, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Passed() || !reflect.DeepEqual(res.Files, []string{"compose.yaml"}) {
		t.Fatalf("unexpected verdict: %+v", res)
	}
	// A generated file is checked under its shipped name.
	res, err = Run(root, inventory, map[string][]byte{"deploy/offline/compose.json": []byte(`{"services": {"app": {"image": "x:1"}}}`)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed() || len(res.Unjustified) == 0 || res.Unjustified[0].Path != "deploy/offline/compose.json" {
		t.Fatalf("generated file not checked: %+v", res)
	}
	if _, err := Run(root, inventory, map[string][]byte{"compose.yaml": []byte("services: {}")}); err == nil {
		t.Fatal("a generated name shadowed a project file")
	}
	if _, err := Run(root, []byte("README.md\x00"), nil); err == nil {
		t.Fatal("an inventory without Compose files passed")
	}
	// The generated document alone does not show the inventory sees the tree.
	if _, err := Run(root, []byte("README.md\x00"), map[string][]byte{"deploy/offline/compose.json": []byte(hardened)}); err == nil {
		t.Fatal("a generated document alone passed for the project's files")
	}
	// An exclusion of a file that is gone is stale.
	if err := os.Remove(filepath.Join(root, "deploy/validation/test-services/compose.yaml")); err != nil {
		t.Fatal(err)
	}
	res, err = Run(root, inventory, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed() || !reflect.DeepEqual(res.StaleExclude, []string{"deploy/validation/test-services/compose.yaml"}) {
		t.Fatalf("stale exclusion passed: %+v", res)
	}
}

// The shipped Compose files hold under the project's own exceptions file,
// (the gate lists the project's files and passes the generated offline one).
func TestProjectComposeFiles(t *testing.T) {
	root := filepath.Join("..", "..")
	// The same inventory as scripts/check-compose.py: tracked files and
	// untracked ones that are not ignored. Walking the tree would also read
	// ignored build outputs (an old dist/offline bundle), which are not the
	// project's files.
	listed, err := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		t.Skipf("not a git checkout: %v", err)
	}
	var inventory []byte
	for _, rel := range strings.Split(string(listed), "\x00") {
		if rel != "" && IsComposeFile(rel) {
			inventory = append(inventory, rel+"\x00"...)
		}
	}
	res, err := Run(root, inventory, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Unjustified {
		t.Errorf("unaccepted: %s", f)
	}
	for _, want := range []string{"deploy/docker/compose.yaml", "deploy/docker/compose.external.yaml"} {
		found := false
		for _, f := range res.Files {
			found = found || f == want
		}
		if !found {
			t.Errorf("%s was not checked", want)
		}
	}
}
