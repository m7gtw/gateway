// Package platformtemplates checks the hosted-platform templates of
// deploy/platforms: each one parses, names the released image, sets exactly
// the variables the shipped configuration reads, and those variables, filled
// the way the platform fills them, start the gateway's configuration.
package platformtemplates

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	bundledconfig "github.com/m7gtw/gateway/config"
	"github.com/m7gtw/gateway/internal/config"
)

const root = "../.."

func read(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(root, path)) // #nosec G304 -- fixed repository paths
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func parseYAML(t *testing.T, path string, into any) {
	t.Helper()
	if err := yaml.Unmarshal(read(t, path), into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// releasedImage is the image every template must name: the version the
// Dockerfile stamps into the binary (deploy/npx/package.json).
func releasedImage(t *testing.T) string {
	t.Helper()
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(read(t, "deploy/npx/package.json"), &pkg); err != nil || pkg.Version == "" {
		t.Fatalf("deploy/npx/package.json version: %v", err)
	}
	return "ghcr.io/m7gtw/gateway:" + pkg.Version
}

// requiredEnv is what the shipped configuration reads from the environment
// and refuses to start without. A new required secret fails every template
// until it is added to them.
func requiredEnv(t *testing.T) []string {
	t.Helper()
	var c struct {
		Features map[string]bool `yaml:"features"`
		Storage  struct {
			DatabaseURLEnv   string `yaml:"database_url_env"`
			EncryptionKeyEnv string `yaml:"provider_encryption_key_env"`
		} `yaml:"storage"`
		Admin struct {
			Token   string `yaml:"token_sha256_env"`
			Viewer  string `yaml:"viewer_token_sha256_env"`
			Session string `yaml:"session_key_env"`
		} `yaml:"admin"`
		Keys []struct {
			Env string `yaml:"sha256_env"`
		} `yaml:"keys"`
		Providers []struct {
			Env string `yaml:"api_key_env"`
		} `yaml:"providers"`
	}
	parseYAML(t, "config/gateway.yaml", &c)
	names := []string{c.Storage.DatabaseURLEnv, c.Storage.EncryptionKeyEnv, c.Admin.Token, c.Admin.Session}
	if c.Features["admin_viewer"] {
		names = append(names, c.Admin.Viewer)
	}
	for _, k := range c.Keys {
		names = append(names, k.Env)
	}
	for _, p := range c.Providers {
		names = append(names, p.Env)
	}
	for _, n := range names {
		if n == "" {
			t.Fatalf("config/gateway.yaml names an empty environment variable: %v", names)
		}
	}
	sort.Strings(names)
	return names
}

// optionalEnv is what the shipped configuration reads only when a flag is
// on. The templates name the released image, which may still need them.
func optionalEnv(t *testing.T) map[string]bool {
	t.Helper()
	var c struct {
		Admin struct {
			Viewer string `yaml:"viewer_token_sha256_env"`
		} `yaml:"admin"`
	}
	parseYAML(t, "config/gateway.yaml", &c)
	return map[string]bool{c.Admin.Viewer: true}
}

// sameSet checks that a template sets every variable the shipped
// configuration requires and, beyond those, only ones it reads. Between two
// releases the templates carry the released image's variables, so a variable
// this configuration made optional may still be there.
func sameSet(t *testing.T, where string, got, want []string) {
	t.Helper()
	got = append([]string(nil), got...)
	sort.Strings(got)
	optional, set, required := optionalEnv(t), map[string]bool{}, map[string]bool{}
	for _, name := range want {
		required[name] = true
	}
	for _, name := range got {
		set[name] = true
		if !required[name] && !optional[name] {
			t.Fatalf("%s sets %s, which the shipped configuration does not read", where, name)
		}
	}
	for _, name := range want {
		if !set[name] {
			t.Fatalf("%s sets %v, the shipped configuration needs %v", where, got, want)
		}
	}
}

func without(names []string, drop string) []string {
	var out []string
	for _, n := range names {
		if n != drop {
			out = append(out, n)
		}
	}
	return out
}

type renderEnv struct {
	Key          string `yaml:"key"`
	Value        string `yaml:"value"`
	Generate     bool   `yaml:"generateValue"`
	Sync         *bool  `yaml:"sync"`
	FromDatabase *struct {
		Name     string `yaml:"name"`
		Property string `yaml:"property"`
	} `yaml:"fromDatabase"`
}

type renderBlueprint struct {
	Services []struct {
		Type    string `yaml:"type"`
		Runtime string `yaml:"runtime"`
		Plan    string `yaml:"plan"`
		Image   struct {
			URL string `yaml:"url"`
		} `yaml:"image"`
		HealthCheckPath string      `yaml:"healthCheckPath"`
		EnvVars         []renderEnv `yaml:"envVars"`
	} `yaml:"services"`
	Databases []struct {
		Name string `yaml:"name"`
		Plan string `yaml:"plan"`
	} `yaml:"databases"`
}

var renderFiles = map[string][2]string{ // file: web plan, database plan
	"deploy/platforms/render/render.yaml":      {"starter", "basic-256mb"},
	"deploy/platforms/render/render.free.yaml": {"free", "free"},
}

func TestRenderBlueprints(t *testing.T) {
	want := requiredEnv(t)
	for path, plans := range renderFiles {
		var b renderBlueprint
		parseYAML(t, path, &b)
		if len(b.Services) != 1 || len(b.Databases) != 1 {
			t.Fatalf("%s: want one service and one database", path)
		}
		s := b.Services[0]
		if s.Type != "web" || s.Runtime != "image" || s.Image.URL != releasedImage(t) || s.HealthCheckPath != "/health/ready" {
			t.Fatalf("%s: service is %+v", path, s)
		}
		if s.Plan != plans[0] || b.Databases[0].Plan != plans[1] {
			t.Fatalf("%s: plans %s/%s, want %v", path, s.Plan, b.Databases[0].Plan, plans)
		}
		var keys []string
		for _, e := range s.EnvVars {
			switch e.Key {
			case "PORT":
				if e.Value != "8080" {
					t.Fatalf("%s: PORT is %q", path, e.Value)
				}
				continue
			case "GATEWAY_ADMIN_ALLOW_INSECURE_HTTP":
				if e.Value != "false" {
					t.Fatalf("%s: the platform serves HTTPS only, cookies must be Secure", path)
				}
				continue
			case "GATEWAY_DATABASE_URL":
				if e.FromDatabase == nil || e.FromDatabase.Name != b.Databases[0].Name || e.FromDatabase.Property != "connectionString" {
					t.Fatalf("%s: the database URL does not come from the Blueprint's database", path)
				}
			case "GATEWAY_UI_SESSION_KEY":
				if !e.Generate {
					t.Fatalf("%s: the session key is not generated", path)
				}
			default:
				// Everything else is typed by the person deploying: a hash or
				// a hexadecimal key Render cannot generate.
				if e.Sync == nil || *e.Sync || e.Generate || e.Value != "" {
					t.Fatalf("%s: %s must be asked for (sync: false) and carry no value", path, e.Key)
				}
			}
			keys = append(keys, e.Key)
		}
		sameSet(t, path, keys, want)
	}
}

// TestRenderBlueprintsMatchOfficialSchema runs when RENDER_BLUEPRINT_SCHEMA
// names a copy of https://render.com/schema/render.yaml.json.
func TestRenderBlueprintsMatchOfficialSchema(t *testing.T) {
	schemaPath := os.Getenv("RENDER_BLUEPRINT_SCHEMA")
	if schemaPath == "" {
		t.Skip("RENDER_BLUEPRINT_SCHEMA is not set")
	}
	schema, err := jsonschema.NewCompiler().Compile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	for path := range renderFiles {
		var doc any
		parseYAML(t, path, &doc)
		if err := schema.Validate(doc); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
}

func TestDigitalOceanTemplate(t *testing.T) {
	const path = ".do/deploy.template.yaml"
	var d struct {
		Spec struct {
			Services []struct {
				Image struct {
					RegistryType string `yaml:"registry_type"`
					Registry     string `yaml:"registry"`
					Repository   string `yaml:"repository"`
					Tag          string `yaml:"tag"`
				} `yaml:"image"`
				HTTPPort    int `yaml:"http_port"`
				HealthCheck struct {
					Path string `yaml:"http_path"`
				} `yaml:"health_check"`
				Envs []struct {
					Key   string `yaml:"key"`
					Scope string `yaml:"scope"`
					Type  string `yaml:"type"`
					Value string `yaml:"value"`
				} `yaml:"envs"`
			} `yaml:"services"`
			Databases []struct {
				Name       string `yaml:"name"`
				Engine     string `yaml:"engine"`
				Production bool   `yaml:"production"`
			} `yaml:"databases"`
		} `yaml:"spec"`
	}
	parseYAML(t, path, &d)
	if len(d.Spec.Services) != 1 || len(d.Spec.Databases) != 1 {
		t.Fatalf("%s: want one service and one database (the button allows no more)", path)
	}
	s, db := d.Spec.Services[0], d.Spec.Databases[0]
	image := "ghcr.io/" + s.Image.Registry + "/" + s.Image.Repository + ":" + s.Image.Tag
	if s.Image.RegistryType != "GHCR" || image != releasedImage(t) || s.HTTPPort != 8080 || s.HealthCheck.Path != "/health/ready" {
		t.Fatalf("%s: service is %+v", path, s)
	}
	if db.Engine != "PG" || db.Production {
		t.Fatalf("%s: the button accepts only a development PostgreSQL, got %+v", path, db)
	}
	var keys []string
	for _, e := range s.Envs {
		if e.Scope != "RUN_TIME" {
			t.Fatalf("%s: %s scope is %q", path, e.Key, e.Scope)
		}
		if e.Key == "GATEWAY_ADMIN_ALLOW_INSECURE_HTTP" {
			if e.Value != "false" {
				t.Fatalf("%s: the platform serves HTTPS only, cookies must be Secure", path)
			}
			continue
		}
		keys = append(keys, e.Key)
		if e.Key == "GATEWAY_DATABASE_URL" {
			if e.Value != "${"+db.Name+".DATABASE_URL}" {
				t.Fatalf("%s: the database URL is %q", path, e.Value)
			}
			continue
		}
		if e.Type != "SECRET" || e.Value != "" {
			t.Fatalf("%s: %s must be a secret without a value, so the form asks for it", path, e.Key)
		}
	}
	sameSet(t, path, keys, requiredEnv(t))
}

func envFile(t *testing.T, body []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, line := range strings.Split(string(body), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("not KEY=VALUE: %q", line)
		}
		out[key] = value
	}
	return out
}

func TestRailwayVariables(t *testing.T) {
	const path = "deploy/platforms/railway/variables.env"
	vars := envFile(t, read(t, path))
	const hex64 = `${{secret(64, "abcdef0123456789")}}`
	want := map[string]string{
		"PORT":                              "8080",
		"GATEWAY_ADMIN_ALLOW_INSECURE_HTTP": "false",
		"GATEWAY_DATABASE_URL":              "${{Postgres.DATABASE_URL}}",
		"GATEWAY_UI_SESSION_KEY":            hex64,
		"GATEWAY_PROVIDER_ENCRYPTION_KEY":   hex64,
	}
	var keys []string
	for key, value := range vars {
		if expected, fixed := want[key]; fixed {
			if value != expected {
				t.Fatalf("%s: %s is %q, want %q", path, key, value, expected)
			}
		} else if value != "" {
			t.Fatalf("%s: %s must be empty, so Railway asks for it", path, key)
		}
		if _, fixed := want[key]; !fixed || strings.HasPrefix(want[key], "${{") {
			keys = append(keys, key)
		}
	}
	sameSet(t, path, keys, requiredEnv(t))
	// Railway's PostgreSQL image crashes without its volume; the template is
	// composed by hand, so the runbook must say where to mount it.
	if !strings.Contains(string(read(t, "deploy/platforms/README.md")), "mounted at `/var/lib/postgresql/data`") {
		t.Fatal("the Railway runbook no longer says where the database volume is mounted")
	}
}

func TestFlyConfig(t *testing.T) {
	body := string(read(t, "deploy/platforms/fly/fly.toml"))
	for _, line := range []string{
		`image = "` + releasedImage(t) + `"`,
		`internal_port = 8080`,
		`force_https = true`,
		`GATEWAY_ADMIN_ALLOW_INSECURE_HTTP = "false"`,
		`path = "/health/ready"`,
	} {
		if !strings.Contains(body, line) {
			t.Fatalf("fly.toml lacks %s", line)
		}
	}
}

// generateSecrets runs the helper into dir and returns its two files.
func generateSecrets(t *testing.T, dir string) (tokens, platform map[string]string) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join(root, "deploy/platforms/generate-secrets.sh"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("sh", script, dir).CombinedOutput() // #nosec G204 -- the repository's own script
	if err != nil {
		t.Fatalf("generate-secrets.sh: %v\n%s", err, out)
	}
	for _, name := range []string{"tokens.env", "platform.env"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v, mode %v", name, err, info.Mode())
		}
	}
	tokenBody, _ := os.ReadFile(filepath.Join(dir, "tokens.env"))      // #nosec G304 -- test directory
	platformBody, _ := os.ReadFile(filepath.Join(dir, "platform.env")) // #nosec G304 -- test directory
	for _, value := range envFile(t, tokenBody) {
		if strings.Contains(string(out), value) || strings.Contains(string(platformBody), value) {
			t.Fatal("a token left tokens.env")
		}
	}
	return envFile(t, tokenBody), envFile(t, platformBody)
}

func TestGenerateSecretsHashesItsTokensAndKeepsThem(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secrets")
	tokens, platform := generateSecrets(t, dir)
	for token, hash := range map[string]string{
		"ADMIN_TOKEN": "GATEWAY_UI_ADMIN_SHA256", "VIEWER_TOKEN": "GATEWAY_UI_VIEWER_SHA256", "CLIENT_TOKEN": "GATEWAY_CLIENT_KEY_SHA256",
	} {
		sum := sha256.Sum256([]byte(tokens[token]))
		if len(tokens[token]) < 64 || platform[hash] != hex.EncodeToString(sum[:]) {
			t.Fatalf("%s is not the SHA-256 of %s", hash, token)
		}
	}
	// A second run writes nothing: new tokens would lock out a running gateway.
	again, _ := generateSecrets(t, dir)
	if again["ADMIN_TOKEN"] != tokens["ADMIN_TOKEN"] {
		t.Fatal("the second run replaced the tokens")
	}
	// Half a pair is refused, never completed with tokens that match nothing.
	if err := os.Remove(filepath.Join(dir, "platform.env")); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", filepath.Join(root, "deploy/platforms/generate-secrets.sh"), dir).CombinedOutput(); err == nil { // #nosec G204 -- the repository's own script
		t.Fatalf("half a pair was accepted:\n%s", out)
	}
}

func randomBytes(t *testing.T) []byte {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// loadShipped validates the image's built-in configuration against the
// current environment, as the gateway does before it opens its port.
func loadShipped() error {
	raw, err := config.BundledProfileYAML(bundledconfig.YAML())
	if err != nil {
		return err
	}
	_, err = config.LoadRaw(raw)
	return err
}

// shipped is the loaded built-in configuration.
func shipped(t *testing.T) *config.Config {
	t.Helper()
	raw, err := config.BundledProfileYAML(bundledconfig.YAML())
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.LoadRaw(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestTemplateVariablesStartTheShippedConfiguration fills the variables the
// way each platform does (the helper's file, Render's base64 value, Railway's
// hexadecimal one) and loads the configuration the image carries.
func TestTemplateVariablesStartTheShippedConfiguration(t *testing.T) {
	_, platform := generateSecrets(t, filepath.Join(t.TempDir(), "secrets"))
	base := func(t *testing.T) {
		for _, name := range requiredEnv(t) {
			t.Setenv(name, "")
		}
		for name, value := range platform {
			t.Setenv(name, value)
		}
		t.Setenv("GATEWAY_DATABASE_URL", "postgres://gateway:secret@db.internal:5432/gateway")
		t.Setenv("OPENAI_API_KEY", "unset")
	}
	t.Run("pasted from platform.env", func(t *testing.T) {
		base(t)
		if err := loadShipped(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("Render generates the session key in base64", func(t *testing.T) {
		base(t)
		t.Setenv("GATEWAY_UI_SESSION_KEY", base64.StdEncoding.EncodeToString(randomBytes(t)))
		if err := loadShipped(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("Railway generates both keys in hexadecimal", func(t *testing.T) {
		base(t)
		t.Setenv("GATEWAY_UI_SESSION_KEY", hex.EncodeToString(randomBytes(t)))
		t.Setenv("GATEWAY_PROVIDER_ENCRYPTION_KEY", hex.EncodeToString(randomBytes(t)))
		if err := loadShipped(); err != nil {
			t.Fatal(err)
		}
	})
	// The setup-token templates: no admin token hash anywhere, the
	// platform's generated secret instead.
	setup := func(t *testing.T, token string) {
		base(t)
		t.Setenv("GATEWAY_UI_ADMIN_SHA256", "")
		t.Setenv("GATEWAY_SETUP_TOKEN", token)
	}
	t.Run("Render generates every secret in base64 and sets no client key", func(t *testing.T) {
		setup(t, base64.StdEncoding.EncodeToString(randomBytes(t)))
		t.Setenv("GATEWAY_UI_SESSION_KEY", base64.StdEncoding.EncodeToString(randomBytes(t)))
		t.Setenv("GATEWAY_PROVIDER_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(randomBytes(t)))
		t.Setenv("GATEWAY_CLIENT_KEY_SHA256", "")
		t.Setenv("OPENAI_API_KEY", "")
		if err := loadShipped(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("Railway generates every secret in hexadecimal", func(t *testing.T) {
		setup(t, hex.EncodeToString(randomBytes(t)))
		for _, name := range []string{"GATEWAY_UI_SESSION_KEY", "GATEWAY_PROVIDER_ENCRYPTION_KEY"} {
			t.Setenv(name, hex.EncodeToString(randomBytes(t)))
		}
		t.Setenv("GATEWAY_CLIENT_KEY_SHA256", "")
		t.Setenv("OPENAI_API_KEY", "")
		if err := loadShipped(); err != nil {
			t.Fatal(err)
		}
	})
	for name, bad := range map[string]string{"a placeholder": "PASTE_A_RANDOM_VALUE", "one repeated character": strings.Repeat("x", 48), "an unexpanded template": `${{secret(64, "abcdef0123456789")}}`[:20]} {
		t.Run("a setup token left as "+name+" never starts a gateway", func(t *testing.T) {
			setup(t, bad)
			if err := loadShipped(); err == nil {
				t.Fatalf("GATEWAY_SETUP_TOKEN=%q started the configuration", bad)
			}
		})
	}
	// Left empty, the configuration loads without any administrator
	// credential (a spent token may be removed), and the boot refuses a
	// database that never had an administrator: gateway.CheckConsoleAdministrator.
	t.Run("an empty setup token is no administrator credential", func(t *testing.T) {
		setup(t, "")
		if c := shipped(t); c.SetupTokenConfigured() || c.SharedAdminTokenConfigured() {
			t.Fatal("an empty setup token counted as a credential")
		}
	})
	// Render generates base64: the encryption key is read in that form too.
	t.Run("a base64 encryption key starts the gateway", func(t *testing.T) {
		base(t)
		t.Setenv("GATEWAY_PROVIDER_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(randomBytes(t)))
		if err := loadShipped(); err != nil {
			t.Fatal(err)
		}
	})
	// No first client key: keys are created in the console.
	t.Run("no client key digest starts the gateway", func(t *testing.T) {
		base(t)
		t.Setenv("GATEWAY_CLIENT_KEY_SHA256", "")
		if c := shipped(t); len(c.KeysMissingCredential()) != 1 {
			t.Fatal("the declared key without a digest is not reported")
		}
	})
	// A placeholder or an empty form field never starts a gateway. The
	// provider key is the exception: without it the gateway starts and lists
	// the provider as missing its credential.
	for _, name := range without(without(requiredEnv(t), "GATEWAY_DATABASE_URL"), "OPENAI_API_KEY") {
		for _, bad := range []string{"", "PASTE_FROM_platform.env"} {
			t.Run(name+" left as "+bad, func(t *testing.T) {
				base(t)
				t.Setenv(name, bad)
				if name == "GATEWAY_CLIENT_KEY_SHA256" && bad == "" {
					return // covered above: it starts, with no client key
				}
				if name == "GATEWAY_UI_ADMIN_SHA256" && bad == "" {
					// No administrator credential at all: refused by the
					// boot's database check, not by the configuration.
					if c := shipped(t); c.SetupTokenConfigured() || c.SharedAdminTokenConfigured() {
						t.Fatal("an empty admin token hash counted as a credential")
					}
					return
				}
				if err := loadShipped(); err == nil {
					t.Fatalf("%s=%q started the configuration", name, bad)
				}
			})
		}
	}
}

// stubs puts fake command-line tools on PATH; each appends its arguments to
// calls.log and its standard input to stdin.log.
func stubs(t *testing.T, names ...string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	body := "#!/bin/sh\necho \"$(basename \"$0\") $*\" >> \"" + dir + "/calls.log\"\n" +
		"case \"$*\" in *'secrets import'*) cat >> \"" + dir + "/stdin.log\";; esac\n" +
		"case \"$*\" in 'status '*|'secrets list'*) exit 1;; *port_forward_command*) printf 'kubectl port-forward svc/gateway 8080';; esac\nexit 0\n"
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil { // #nosec G306 -- an executable stub
			t.Fatal(err)
		}
	}
	return dir
}

func runScript(t *testing.T, script, stubDir string, env []string, args ...string) (string, error) {
	t.Helper()
	path, err := filepath.Abs(filepath.Join(root, script))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{path}, args...)...) // #nosec G204 -- the repository's own script
	cmd.Dir = t.TempDir()
	cmd.Env = append([]string{"PATH=" + stubDir + ":/usr/bin:/bin", "HOME=" + cmd.Dir}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestFlyScriptSendsSecretsThroughStandardInput(t *testing.T) {
	dir := stubs(t, "fly")
	out, err := runScript(t, "deploy/platforms/fly/deploy.sh", dir, []string{"FLY_APP=demo", "OPENAI_API_KEY=sk-test-value"})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls.log")) // #nosec G304 -- test directory
	stdin, _ := os.ReadFile(filepath.Join(dir, "stdin.log")) // #nosec G304 -- test directory
	for _, step := range []string{"apps create demo", "mpg create --name demo-db", "mpg attach --app demo --variable-name GATEWAY_DATABASE_URL", "secrets import --stage --app demo", "deploy --config"} {
		if !strings.Contains(string(calls), step) {
			t.Fatalf("fly was not asked to %q:\n%s", step, calls)
		}
	}
	sent := envFile(t, stdin)
	var keys []string
	for key, value := range sent {
		keys = append(keys, key)
		if strings.Contains(string(calls), value) || strings.Contains(out, value) {
			t.Fatalf("%s reached a command line or the output", key)
		}
	}
	// The database URL is set by `fly mpg attach`.
	sameSet(t, "fly secrets import", keys, without(requiredEnv(t), "GATEWAY_DATABASE_URL"))
	if !strings.Contains(out, "https://demo.fly.dev/ui/") {
		t.Fatalf("the script does not end with the console address:\n%s", out)
	}

	if out, err := runScript(t, "deploy/platforms/fly/deploy.sh", dir, nil); err == nil || !strings.Contains(out, "FLY_APP") {
		t.Fatalf("no app name: %v\n%s", err, out)
	}
}

func TestCloudShellScript(t *testing.T) {
	for cloud, c := range map[string]struct {
		env  string
		call string
	}{
		"gcp":   {"LOCATION=us-central1", "gcloud container clusters get-credentials demo --location us-central1"},
		"aws":   {"REGION=us-east-1", "aws eks update-kubeconfig --name demo --region us-east-1"},
		"azure": {"RESOURCE_GROUP=group", "az aks get-credentials --name demo --resource-group group"},
	} {
		dir := stubs(t, "gcloud", "aws", "az", "kubectl", "terraform", "chmod")
		out, err := runScript(t, "deploy/platforms/cloud-shell/install.sh", dir, []string{"CLUSTER=demo", c.env}, cloud)
		if err != nil {
			t.Fatalf("%s: %v\n%s", cloud, err, out)
		}
		calls, _ := os.ReadFile(filepath.Join(dir, "calls.log")) // #nosec G304 -- test directory
		applied := regexp.MustCompile(`terraform -chdir=\S+/deploy/terraform/local apply -var kubeconfig_path=\S+\.m7gtw-cloud-shell\.kubeconfig -var expose=none`)
		if !strings.Contains(string(calls), c.call) || !applied.Match(calls) {
			t.Fatalf("%s: calls were\n%s", cloud, calls)
		}
		// The state warning comes before Terraform is asked to apply.
		warning, apply := strings.Index(out, "holds the administrator token"), strings.Index(out, "m7gtw is installed")
		if warning < 0 || apply < warning {
			t.Fatalf("%s: no state warning before the install:\n%s", cloud, out)
		}
		// A missing setting stops before any cloud call.
		dir = stubs(t, "gcloud", "aws", "az", "kubectl", "terraform", "chmod")
		if out, err := runScript(t, "deploy/platforms/cloud-shell/install.sh", dir, []string{"CLUSTER=demo"}, cloud); err == nil {
			t.Fatalf("%s without its location was accepted:\n%s", cloud, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "calls.log")); err == nil {
			t.Fatalf("%s: a cloud command ran without its location", cloud)
		}
	}
	dir := stubs(t, "kubectl", "terraform")
	if out, err := runScript(t, "deploy/platforms/cloud-shell/install.sh", dir, []string{"CLUSTER=demo"}, "other"); err == nil {
		t.Fatalf("an unknown cloud was accepted:\n%s", out)
	}
}

// TestPagesCarryTheSameLinks keeps the links a reader clicks equal to the
// files they deploy.
func TestPagesCarryTheSameLinks(t *testing.T) {
	for _, page := range []string{"deploy/platforms/README.md", "docs/hosted-platforms.md"} {
		body := string(read(t, page))
		for _, link := range []string{
			"https://render.com/deploy?repo=https://github.com/m7gtw/gateway&blueprintPath=deploy/platforms/render/render.yaml",
			"https://cloud.digitalocean.com/apps/new?repo=https://github.com/m7gtw/gateway/tree/main",
		} {
			if !strings.Contains(body, link) {
				t.Fatalf("%s lacks %s", page, link)
			}
		}
	}
}
