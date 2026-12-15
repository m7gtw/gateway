package deploytest

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

var helmChart = filepath.Join("..", "..", "deploy", "helm", "gateway")

func requireHelm(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Fatal("Helm required")
	}
}

func adminTokenOf(t *testing.T, docs []map[string]any) string {
	t.Helper()
	secret := object(t, docs, "Secret", "gateway-gateway-admin-token")
	annotations := nested(t, secret, "metadata", "annotations")
	if annotations["helm.sh/hook"] != "pre-install,pre-upgrade" || annotations["helm.sh/hook-weight"] != "-20" {
		t.Fatalf("the generated Secret must exist before the migration Job: %v", annotations)
	}
	data := nested(t, secret, "data")
	token, err := base64.StdEncoding.DecodeString(data["token"].(string))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := base64.StdEncoding.DecodeString(data["sha256"].(string))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(token)
	if string(digest) != hex.EncodeToString(sum[:]) {
		t.Fatal("the sha256 key is not the SHA-256 of the token")
	}
	return string(token)
}

// The container's GATEWAY_UI_ADMIN_SHA256 entry, or nil.
func adminHashEnv(t *testing.T, workload map[string]any) map[string]any {
	t.Helper()
	pod := nested(t, workload, "spec", "template", "spec")
	container := pod["containers"].([]any)[0].(map[string]any)
	for _, entry := range container["env"].([]any) {
		if env := entry.(map[string]any); env["name"] == "GATEWAY_UI_ADMIN_SHA256" {
			return env
		}
	}
	return nil
}

func TestHelmGeneratesTheAdminTokenOnlyWhenAsked(t *testing.T) {
	requireHelm(t)
	docs := documents(t, command(t, "helm", "template", "gateway", helmChart, "--namespace", "m7gtw"))
	for _, document := range docs {
		if metadata, _ := document["metadata"].(map[string]any); metadata["name"] == "gateway-gateway-admin-token" {
			t.Fatal("the default release generates an admin token")
		}
	}
	if adminHashEnv(t, object(t, docs, "Deployment", "gateway-gateway")) != nil {
		t.Fatal("the default release overrides the admin hash of gateway.existingSecret")
	}

	docs = documents(t, command(t, "helm", "template", "gateway", helmChart, "--namespace", "m7gtw", "--set", "gateway.adminToken.generate=true"))
	token := adminTokenOf(t, docs)
	if !regexp.MustCompile(`^gw_admin_[0-9a-f]{64}$`).MatchString(token) {
		t.Fatal("the generated token is not gw_admin_ and 64 hex digits")
	}
	if other := adminTokenOf(t, documents(t, command(t, "helm", "template", "gateway", helmChart, "--namespace", "m7gtw", "--set", "gateway.adminToken.generate=true"))); other == token {
		t.Fatal("two installs generated the same token")
	}
	want := map[string]any{"secretKeyRef": map[string]any{"name": "gateway-gateway-admin-token", "key": "sha256"}}
	deployment := object(t, docs, "Deployment", "gateway-gateway")
	if env := adminHashEnv(t, deployment); env == nil || !equalJSON(env["valueFrom"], want) {
		t.Fatalf("the gateway does not read the generated hash: %v", env)
	}
	// The Pods roll when the token changes: the checksum is of the token the
	// Secret holds in the same render, not of another random one.
	if got := nested(t, deployment, "spec", "template", "metadata", "annotations")["checksum/admin-token"]; got != tokenChecksum(token) {
		t.Fatalf("checksum/admin-token %v is not the checksum of the Secret's token", got)
	}

	// The migration Job validates the same configuration before the release
	// exists, so it reads the same hash from the same hook Secret.
	profile := filepath.Join("..", "..", "deploy", "helm", "security-scan", "external.yaml")
	docs = documents(t, command(t, "helm", "template", "gateway", helmChart, "--namespace", "m7gtw", "-f", profile, "--set", "gateway.adminToken.generate=true"))
	if env := adminHashEnv(t, object(t, docs, "Job", "gateway-gateway-migrate")); env == nil || !equalJSON(env["valueFrom"], want) {
		t.Fatalf("the migration Job does not read the generated hash: %v", env)
	}

	// The YAML's admin.token_sha256_env names the variable.
	config := filepath.Join(t.TempDir(), "gateway.yaml")
	shipped, err := os.ReadFile(filepath.Join(helmChart, "files", "gateway.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	renamed := strings.Replace(string(shipped), "token_sha256_env: GATEWAY_UI_ADMIN_SHA256", "token_sha256_env: CONSOLE_ADMIN_HASH", 1)
	if renamed == string(shipped) {
		t.Fatal("the shipped YAML no longer names GATEWAY_UI_ADMIN_SHA256")
	}
	if err := os.WriteFile(config, []byte(renamed), 0o600); err != nil {
		t.Fatal(err)
	}
	output := string(command(t, "helm", "template", "gateway", helmChart, "--namespace", "m7gtw", "--set", "gateway.adminToken.generate=true", "--set-file", "gateway.config="+config, "--show-only", "templates/gateway.yaml"))
	if !strings.Contains(output, "- name: CONSOLE_ADMIN_HASH\n") || strings.Contains(output, "- name: GATEWAY_UI_ADMIN_SHA256\n") {
		t.Fatal("the hash does not follow admin.token_sha256_env")
	}

	// An external ConfigMap's YAML is never read: the variable must be named.
	refused, err := exec.Command("helm", "template", "gateway", helmChart, "--namespace", "m7gtw", "--set", "gateway.adminToken.generate=true", "--set", "gateway.existingConfigMap=mine").CombinedOutput()
	if err == nil || !strings.Contains(string(refused), "needs gateway.adminToken.sha256Env") {
		t.Fatalf("generate with an external ConfigMap and no sha256Env rendered: %s", refused)
	}
	output = string(command(t, "helm", "template", "gateway", helmChart, "--namespace", "m7gtw", "--set", "gateway.adminToken.generate=true", "--set", "gateway.existingConfigMap=mine", "--set", "gateway.adminToken.sha256Env=MINE_ADMIN_HASH", "--show-only", "templates/gateway.yaml"))
	if !strings.Contains(output, "- name: MINE_ADMIN_HASH\n") {
		t.Fatal("gateway.adminToken.sha256Env does not name the variable")
	}
}

func tokenChecksum(token string) string {
	first := sha256.Sum256([]byte(token))
	second := sha256.Sum256([]byte(hex.EncodeToString(first[:])))
	return hex.EncodeToString(second[:])
}

// Discovery entries of namespaced kinds, for the stand-in API.
func resources(kinds ...string) string {
	entries := make([]string, len(kinds))
	for i, kind := range kinds {
		plural := strings.ToLower(kind) + "s"
		if strings.HasSuffix(kind, "s") {
			plural = strings.ToLower(kind) + "es"
		}
		entries[i] = `{"name":"` + plural + `","singularName":"` + strings.ToLower(kind) + `","namespaced":true,"kind":"` + kind + `","verbs":["get","list","create","patch"]}`
	}
	return strings.Join(entries, ",")
}

func equalJSON(a, b any) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

// An upgrade keeps the token: helm, rendering against a stand-in Kubernetes
// API that already holds the Secret, takes the token from it (lookup).
func TestHelmUpgradeKeepsTheGeneratedAdminToken(t *testing.T) {
	requireHelm(t)
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	existing := "gw_admin_" + hex.EncodeToString(secret)
	var mu sync.Mutex
	looked := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/version":
			_, _ = w.Write([]byte(`{"major":"1","minor":"31","gitVersion":"v1.31.0"}`))
		case "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"],"serverAddressByClientCIDRs":[{"clientCIDR":"0.0.0.0/0","serverAddress":"127.0.0.1"}]}`))
		case "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"apps","versions":[{"groupVersion":"apps/v1","version":"v1"}],"preferredVersion":{"groupVersion":"apps/v1","version":"v1"}}]}`))
		case "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[` + resources("ConfigMap", "Secret", "Service", "ServiceAccount", "PersistentVolumeClaim") + `]}`))
		case "/apis/apps/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"apps/v1","resources":[` + resources("Deployment", "StatefulSet") + `]}`))
		case "/api/v1/namespaces/m7gtw/secrets/gateway-gateway-admin-token":
			mu.Lock()
			looked = true
			mu.Unlock()
			sum := sha256.Sum256([]byte(existing))
			body, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "Secret",
				"metadata": map[string]any{"name": "gateway-gateway-admin-token", "namespace": "m7gtw"},
				"data": map[string]string{"token": base64.StdEncoding.EncodeToString([]byte(existing)),
					"sha256": base64.StdEncoding.EncodeToString([]byte(hex.EncodeToString(sum[:])))}})
			_, _ = w.Write(body)
		default:
			t.Logf("stand-in API: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
	defer api.Close()
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	config := "apiVersion: v1\nkind: Config\nclusters: [{name: stand-in, cluster: {server: " + api.URL + "}}]\n" +
		"users: [{name: stand-in, user: {}}]\ncontexts: [{name: stand-in, context: {cluster: stand-in, user: stand-in, namespace: m7gtw}}]\ncurrent-context: stand-in\n"
	if err := os.WriteFile(kubeconfig, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	docs := documents(t, command(t, "helm", "template", "gateway", helmChart, "--namespace", "m7gtw", "--kubeconfig", kubeconfig,
		"--dry-run=server", "--disable-openapi-validation", "--set", "gateway.adminToken.generate=true",
		"--show-only", "templates/admin-token.yaml", "--show-only", "templates/gateway.yaml"))
	mu.Lock()
	defer mu.Unlock()
	if !looked {
		t.Fatal("helm never asked the API for the existing Secret")
	}
	if adminTokenOf(t, docs) != existing {
		t.Fatal("an upgrade replaced the generated admin token")
	}
	// The same token, the same checksum: an upgrade does not roll the Pods for it.
	if got := nested(t, object(t, docs, "Deployment", "gateway-gateway"), "spec", "template", "metadata", "annotations")["checksum/admin-token"]; got != tokenChecksum(existing) {
		t.Fatalf("checksum/admin-token %v changed on an upgrade that kept the token", got)
	}
}

// NOTES.txt prints a command, never the token; run with stand-in kubectl and
// clipboard tools, it puts the token on the clipboard's standard input only.
func TestHelmNotesCopyTheAdminTokenWithoutPrintingIt(t *testing.T) {
	requireHelm(t)
	notes := string(command(t, "helm", "install", "gateway", helmChart, "--namespace", "m7gtw", "--dry-run=client", "--set", "gateway.adminToken.generate=true"))
	if strings.Contains(string(command(t, "helm", "install", "gateway", helmChart, "--namespace", "m7gtw", "--dry-run=client")), "admin-token") {
		t.Fatal("NOTES.txt names a generated token the release does not have")
	}
	line := regexp.MustCompile(`(?m)^  (kubectl -n m7gtw get secret gateway-gateway-admin-token .*)$`).FindStringSubmatch(notes)
	if line == nil {
		t.Fatalf("NOTES.txt gives no copy command:\n%s", notes)
	}
	if !strings.Contains(notes, "https://m7gtw.com/docs/features/console/#turn-off-the-shared-token-sign-in") {
		t.Fatal("NOTES.txt does not point at turning the shared token off")
	}
	if !strings.Contains(notes, "-o go-template='{{.data.token | base64decode}}' | Set-Clipboard") {
		t.Fatal("NOTES.txt gives no PowerShell copy command")
	}
	// The chart's notes, the Terraform module's output and the release binary's
	// page carry one clipboard picker: a fix to one must reach the others.
	picker := regexp.MustCompile(`\| sh -c '([^']*)'`)
	notesPicker := picker.FindStringSubmatch(line[1])
	if notesPicker == nil {
		t.Fatal("the copy command pipes into no sh -c")
	}
	for _, file := range []string{filepath.Join("..", "..", "deploy", "terraform", "local", "outputs.tf"), filepath.Join("..", "..", "docs", "install-binary.md")} {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		other := regexp.MustCompile(`sh -c '([^']*)'`).FindSubmatch([]byte(strings.ReplaceAll(string(text), `\"`, `"`)))
		if other == nil || string(other[1]) != notesPicker[1] {
			t.Fatalf("%s carries another clipboard picker than NOTES.txt", file)
		}
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	token := "gw_admin_" + hex.EncodeToString(secret)
	tools, record := t.TempDir(), t.TempDir()
	for _, name := range []string{"sh", "cat"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	scripts := map[string]string{
		"kubectl": "#!/bin/sh\n[ \"$*\" = '-n m7gtw get secret gateway-gateway-admin-token -o go-template={{.data.token | base64decode}}' ] || exit 9\nprintf %s '" + token + "'\n",
		"wl-copy": "#!/bin/sh\nprintf '%s\\n' \"$0\" \"$@\" > \"$RECORD/argv\"\ncat > \"$RECORD/stdin\"\n",
	}
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(tools, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := exec.Command("sh", "-c", line[1])
	run.Env = []string{"PATH=" + tools, "RECORD=" + record, "WAYLAND_DISPLAY=wayland-0"}
	output, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("the copy command failed: %v %s", err, output)
	}
	if strings.Contains(string(output), token) {
		t.Fatal("the copy command printed the token")
	}
	if got, _ := os.ReadFile(filepath.Join(record, "stdin")); string(got) != token {
		t.Fatal("the clipboard tool did not read the token on its standard input")
	}
	if argv, _ := os.ReadFile(filepath.Join(record, "argv")); string(argv) != filepath.Join(tools, "wl-copy")+"\n" {
		t.Fatalf("the clipboard tool got arguments: %q", argv)
	}
}
