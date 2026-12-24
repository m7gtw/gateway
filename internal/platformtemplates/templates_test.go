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
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"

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

// requiredEnv lists the environment inputs provisioned by the deployment
// templates. Optional viewer credentials are configured after deployment.
func requiredEnv(t *testing.T) []string {
	t.Helper()
	var c struct {
		Storage struct {
			DatabaseURLEnv   string `yaml:"database_url_env"`
			EncryptionKeyEnv string `yaml:"provider_encryption_key_env"`
		} `yaml:"storage"`
		Admin struct {
			Token   string `yaml:"token_sha256_env"`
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

// setupEnv is requiredEnv for a template whose first administrator comes
// from the setup token: the platform sets that secret instead of the admin
// token's hash, and no client key, which is created in the console.
func setupEnv(t *testing.T) []string {
	t.Helper()
	var c struct {
		Features map[string]bool `yaml:"features"`
		Admin    struct {
			Token string `yaml:"token_sha256_env"`
			Setup string `yaml:"setup_token_env"`
		} `yaml:"admin"`
		Keys []struct {
			Env string `yaml:"sha256_env"`
		} `yaml:"keys"`
	}
	parseYAML(t, "config/gateway.yaml", &c)
	if !c.Features["setup_token"] || c.Admin.Setup == "" {
		t.Fatal("config/gateway.yaml no longer offers the setup token the templates rely on")
	}
	names := append(without(requiredEnv(t), c.Admin.Token), c.Admin.Setup)
	for _, k := range c.Keys {
		names = without(names, k.Env)
	}
	sort.Strings(names)
	return names
}

func sameSet(t *testing.T, where string, got, want []string) {
	t.Helper()
	got = append([]string(nil), got...)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s sets %v, the shipped configuration needs %v", where, got, want)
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
	want := setupEnv(t)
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
			case "GATEWAY_UI_SESSION_KEY", "GATEWAY_SETUP_TOKEN", "GATEWAY_PROVIDER_ENCRYPTION_KEY":
				// Render generates all three: nothing is prepared on a machine.
				if !e.Generate || e.Value != "" || e.Sync != nil {
					t.Fatalf("%s: %s is not generated by Render", path, e.Key)
				}
			default:
				// Only the optional provider key is left to the person deploying.
				if e.Key != "OPENAI_API_KEY" {
					t.Fatalf("%s: %s is asked for; Render can generate every secret", path, e.Key)
				}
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
	sameSet(t, path, keys, setupEnv(t))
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
		// The one-use secret of the first administrator.
		"GATEWAY_SETUP_TOKEN": hex64,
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
	sameSet(t, path, keys, setupEnv(t))
	// Railway's PostgreSQL image crashes without its volume; the template is
	// composed by hand, so the runbook must say where to mount it.
	if !strings.Contains(string(read(t, "deploy/platforms/README.md")), "mounted at `/var/lib/postgresql/data`") {
		t.Fatal("the Railway runbook no longer says where the database volume is mounted")
	}
	for key, value := range vars {
		if value == "" && key != "OPENAI_API_KEY" {
			t.Fatalf("%s: %s is left for the person deploying; only the provider key may be", path, key)
		}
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
		"ADMIN_TOKEN": "GATEWAY_UI_ADMIN_SHA256", "CLIENT_TOKEN": "GATEWAY_CLIENT_KEY_SHA256",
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
		for _, name := range append(requiredEnv(t), "GATEWAY_UI_VIEWER_SHA256", "GATEWAY_SETUP_TOKEN") {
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
	t.Run("viewer credential omitted", func(t *testing.T) {
		base(t)
		c := shipped(t)
		if c.FeatureOn("admin_viewer") || c.FeatureRequirements()["admin_viewer"].Detail == "" {
			t.Fatal("viewer enabled without a digest")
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
	// Missing feature credentials leave the affected feature unavailable.
	// Configured placeholders still fail startup.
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
				inactive := map[string]string{
					"GATEWAY_UI_SESSION_KEY":          "ui",
					"GATEWAY_PROVIDER_ENCRYPTION_KEY": "provider_management",
				}[name]
				if bad == "" && inactive != "" {
					if c := shipped(t); c.FeatureOn(inactive) || c.FeatureRequirements()[inactive].Detail == "" {
						t.Fatalf("%s was active without %s", inactive, name)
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
	for _, page := range withDocsPage("deploy/platforms/README.md") {
		body := string(read(t, page))
		for _, link := range []string{
			"https://render.com/deploy?repo=https://github.com/m7gtw/gateway&blueprintPath=deploy/platforms/render/render.yaml",
			"https://cloud.digitalocean.com/apps/new?repo=https://github.com/m7gtw/gateway/tree/main",
		} {
			if !strings.Contains(body, link) {
				t.Fatalf("%s lacks %s", page, link)
			}
		}
		for cloud := range cloudTemplates {
			if !strings.Contains(body, "deploy/platforms/"+cloud) {
				t.Fatalf("%s does not say where the %s folder is", page, cloud)
			}
		}
	}
}

// cloudTemplates are the Terraform folders of the three clouds' managed
// container services. pieces are the lines each one must keep, compared with
// runs of spaces collapsed so that terraform fmt's alignment does not matter.
var cloudTemplates = map[string]struct {
	image  string
	pieces []string
}{
	"gcp": {
		// Cloud Run pulls only from Artifact Registry, through a remote
		// repository that proxies ghcr.io.
		image: `/m7gtw/gateway:${var.gateway_version}"`,
		pieces: []string{
			`uri = "https://ghcr.io"`,
			`database_version = "POSTGRES_16"`,
			`deletion_protection = var.deletion_protection`,
			`ssl_mode = "ENCRYPTED_ONLY"`,
			// PostgreSQL's own logging, which the configuration scan requires.
			"database_flags {\nname = \"log_checkpoints\"\nvalue = \"on\"",
			"database_flags {\nname = \"log_connections\"\nvalue = \"on\"",
			"database_flags {\nname = \"log_disconnections\"\nvalue = \"on\"",
			"database_flags {\nname = \"log_lock_waits\"\nvalue = \"on\"",
			"database_flags {\nname = \"log_temp_files\"\nvalue = \"0\"",
			`?host=/cloudsql/${google_sql_database_instance.gateway.connection_name}`,
			`cloud_sql_instance {`,
			`mount_path = "/cloudsql"`,
			`secret_key_ref {`,
			`role = "roles/secretmanager.secretAccessor"`,
			`role = "roles/cloudsql.client"`,
			`container_port = 8080`,
			`max_instance_count = 1`,
			`startup_cpu_boost = true`,
			// The smallest Cloud SQL machine needs most of the default minute.
			"name = \"GATEWAY_DATABASE_MIGRATION_TIMEOUT\"\nvalue = \"180s\"",
			`failure_threshold = 48`,
			`deletion_policy = "ABANDON"`,
			`path = "/health/ready"`,
			`path = "/health/live"`,
			`disable_on_destroy = false`,
		},
	},
	"azure": {
		image: `image = "ghcr.io/m7gtw/gateway:${var.gateway_version}"`,
		pieces: []string{
			`version = "16"`,
			`public_network_access_enabled = false`,
			`delegated_subnet_id = azurerm_subnet.database.id`,
			`?sslmode=require"`,
			`secret_name = lower(replace(env.value, "_", "-"))`,
			`external_enabled = true`,
			`allow_insecure_connections = false`,
			`target_port = 8080`,
			`max_replicas = 1`,
			`path = "/health/ready"`,
			`path = "/health/live"`,
		},
	},
	"aws": {
		image: `image = "ghcr.io/m7gtw/gateway:${var.gateway_version}"`,
		pieces: []string{
			`engine_version = "16"`,
			`publicly_accessible = false`,
			`storage_encrypted = true`,
			`deletion_protection = var.deletion_protection`,
			`?sslmode=require"`,
			`type = "SecureString"`,
			`secrets = [for key in sort(tolist(local.secret_names)) : { name = key, valueFrom = aws_ssm_parameter.gateway[key].arn }]`,
			`Action = "ssm:GetParameters"`,
			`requires_compatibilities = ["FARGATE"]`,
			`readonlyRootFilesystem = true`,
			`portMappings = [{ containerPort = 8080, protocol = "tcp" }]`,
			`desired_count = 1`,
			`assign_public_ip = true`,
			`idle_timeout = var.idle_timeout_seconds`,
			`path = "/health/ready"`,
			`security_groups = [aws_security_group.balancer.id]`,
			// A rule for the network's own range lets nothing in: CloudFront keeps its addresses.
			`prefix_list_ids = [data.aws_ec2_managed_prefix_list.cloudfront.id]`,
			`security_groups = [aws_security_group.gateway.id]`,
			`origin_protocol_policy = "http-only"`,
			`viewer_protocol_policy = "redirect-to-https"`,
			`name = "Managed-CachingDisabled"`,
			`name = "Managed-AllViewer"`,
			`compress = false`,
		},
	},
}

// TestAWSCertificateSwitch: with certificate_arn the load balancer is public
// and serves HTTPS itself, and nothing of CloudFront is created; without it
// the load balancer stays internal behind CloudFront. Each line below is one
// side of that switch.
func TestAWSCertificateSwitch(t *testing.T) {
	main := hclCode(t, "deploy/platforms/aws/main.tf")
	for _, piece := range []string{
		`own_certificate = var.certificate_arn != ""`,
		`internal = !local.own_certificate`,
		`subnets = local.own_certificate ? aws_subnet.public[*].id : aws_subnet.private[*].id`,
		`port = local.own_certificate ? 443 : 80`,
		`protocol = local.own_certificate ? "HTTPS" : "HTTP"`,
		`certificate_arn = local.own_certificate ? var.certificate_arn : null`,
		`ssl_policy = local.own_certificate ? "ELBSecurityPolicy-TLS13-1-2-2021-06" : null`,
		// Plain HTTP on the public load balancer only redirects.
		"resource \"aws_lb_listener\" \"redirect\" {\ncount = local.own_certificate ? 1 : 0",
		"type = \"redirect\"\nredirect {\nport = \"443\"\nprotocol = \"HTTPS\"\nstatus_code = \"HTTP_301\"",
		// The internal load balancer admits CloudFront only; the public one, anyone.
		"for_each = local.own_certificate ? [] : [80]",
		"for_each = local.own_certificate ? [443, 80] : []",
		"resource \"aws_cloudfront_vpc_origin\" \"gateway\" {\ncount = local.own_certificate ? 0 : 1",
		"resource \"aws_cloudfront_distribution\" \"gateway\" {\ncount = local.own_certificate ? 0 : 1",
	} {
		if !strings.Contains(main, piece) {
			t.Fatalf("aws/main.tf lacks %q", piece)
		}
	}
	variables := hclCode(t, "deploy/platforms/aws/variables.tf")
	for name, value := range map[string]string{"certificate_arn": `""`, "domain": `""`, "idle_timeout_seconds": "300", "response_timeout_seconds": "60"} {
		if !regexp.MustCompile(`variable "` + name + `" \{[^}]*\ndefault = ` + regexp.QuoteMeta(value) + `\n`).MatchString(variables) {
			t.Fatalf("aws/variables.tf: %s does not default to %s", name, value)
		}
	}
	// A value that is not a certificate ARN is refused at plan time.
	if !strings.Contains(variables, `condition = var.certificate_arn == "" || can(regex("^arn:aws[a-z-]*:acm:`) {
		t.Fatal("aws/variables.tf no longer validates certificate_arn")
	}
	for _, page := range withDocsPage("deploy/platforms/aws/README.md") {
		body := string(read(t, page))
		for _, word := range []string{"certificate_arn", "idle_timeout_seconds", "load_balancer_dns_name"} {
			if !strings.Contains(body, word) {
				t.Fatalf("%s does not explain %s", page, word)
			}
		}
	}
}

// TestAWSGatewayClosesIdleConnectionsLast: the side in front must close an
// idle connection first, or the load balancer reuses a connection the
// gateway just closed and answers 502. For every idle_timeout_seconds the
// variable accepts, the gateway's idle timeout (GATEWAY_HTTP_IDLE_TIMEOUT)
// is longer than the load balancer's and than CloudFront's keep-alive, and
// within server.idle_timeout's 30-minute maximum.
func TestAWSGatewayClosesIdleConnectionsLast(t *testing.T) {
	main := hclCode(t, "deploy/platforms/aws/main.tf")
	variables := hclCode(t, "deploy/platforms/aws/variables.tf")
	number := func(body, pattern string) []int {
		t.Helper()
		m := regexp.MustCompile(pattern).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("no %s", pattern)
		}
		var out []int
		for _, v := range m[1:] {
			n, err := strconv.Atoi(v)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, n)
		}
		return out
	}
	formula := number(main, `gateway_idle_timeout_seconds = max\(var\.idle_timeout_seconds, (\d+)\) \+ (\d+)\n`)
	keepalive := number(main, `origin_keepalive_timeout = (\d+)\n`)[0]
	bounds := number(variables, `condition = var\.idle_timeout_seconds >= (\d+) && var\.idle_timeout_seconds <= (\d+)\n`)
	if !strings.Contains(main, `{ name = "GATEWAY_HTTP_IDLE_TIMEOUT", value = "${local.gateway_idle_timeout_seconds}s" },`) {
		t.Fatal("the task definition does not set the gateway's idle timeout")
	}
	for idle := bounds[0]; idle <= bounds[1]; idle++ {
		gateway := max(idle, formula[0]) + formula[1]
		if gateway <= idle || gateway <= keepalive || gateway > 1800 {
			t.Fatalf("idle_timeout_seconds %d: gateway %d s, CloudFront keep-alive %d s", idle, gateway, keepalive)
		}
	}
}

var spaces = regexp.MustCompile(`[ \t]+`)

// hclCode is a Terraform file without its comments and with single spaces.
func hclCode(t *testing.T, path string) string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(string(read(t, path)), "\n") {
		line = strings.TrimSpace(spaces.ReplaceAllString(line, " "))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func TestCloudTerraformTemplates(t *testing.T) {
	version := strings.TrimPrefix(releasedImage(t), "ghcr.io/m7gtw/gateway:")
	envName := regexp.MustCompile(`\b(GATEWAY_[A-Z0-9_]+|OPENAI_API_KEY)\b`)
	pinned := regexp.MustCompile(`(?m)^version = "([^"]*)"$`)
	exact := regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	defaultVersion := regexp.MustCompile(`variable "gateway_version" \{[^}]*\ndefault = "([^"]*)"`)
	for cloud, want := range cloudTemplates {
		dir := "deploy/platforms/" + cloud + "/"
		main := hclCode(t, dir+"main.tf")
		if !strings.Contains(main, want.image) {
			t.Fatalf("%s: main.tf does not run the published image (%s)", cloud, want.image)
		}
		got := defaultVersion.FindStringSubmatch(hclCode(t, dir+"variables.tf"))
		if got == nil || got[1] != version {
			t.Fatalf("%s: gateway_version defaults to %v, the released version is %s", cloud, got, version)
		}
		for _, piece := range want.pieces {
			if !strings.Contains(main, piece) {
				t.Fatalf("%s: main.tf lacks %q", cloud, piece)
			}
		}
		// The platform serves HTTPS only: cookies must be Secure.
		if !regexp.MustCompile(`GATEWAY_ADMIN_ALLOW_INSECURE_HTTP"?(,? value)?\s*(=|\n\s*value =) "false"`).MatchString(main) {
			t.Fatalf("%s: GATEWAY_ADMIN_ALLOW_INSECURE_HTTP is not \"false\"", cloud)
		}
		seen := map[string]bool{}
		var keys []string
		for _, name := range envName.FindAllString(main, -1) {
			// Settings, not secrets: neither is in the required set.
			if name != "GATEWAY_ADMIN_ALLOW_INSECURE_HTTP" && name != config.MigrationTimeoutEnvironment && name != config.IdleTimeoutEnvironment && !seen[name] {
				seen[name] = true
				keys = append(keys, name)
			}
		}
		sameSet(t, dir+"main.tf", keys, requiredEnv(t))

		// Exact provider versions, and the checksums that go with them.
		versions := pinned.FindAllStringSubmatch(hclCode(t, dir+"versions.tf"), -1)
		if len(versions) < 2 {
			t.Fatalf("%s: versions.tf pins %d providers", cloud, len(versions))
		}
		lock := string(read(t, dir+".terraform.lock.hcl"))
		for _, v := range versions {
			if !exact.MatchString(v[1]) {
				t.Fatalf("%s: provider version %q is not exact", cloud, v[1])
			}
			if !strings.Contains(lock, `version     = "`+v[1]+`"`) {
				t.Fatalf("%s: .terraform.lock.hcl does not pin %s", cloud, v[1])
			}
		}
		readme := string(read(t, dir+"README.md"))
		for _, step := range []string{"generate-secrets.sh", "terraform init", "terraform apply", "verify.sh", "terraform destroy", "audit.sh", "terraform.tfstate"} {
			if !strings.Contains(readme, step) {
				t.Fatalf("%s: the README lacks %s", cloud, step)
			}
		}
	}
}

// answering puts one fake command-line tool on PATH per name. It logs its
// arguments, prints STUB_OUTPUT and exits STUB_EXIT.
func answering(t *testing.T, names ...string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	body := "#!/bin/sh\necho \"$(basename \"$0\") $*\" >> \"" + dir + "/calls.log\"\n" +
		"[ -z \"${STUB_OUTPUT:-}\" ] || echo \"$STUB_OUTPUT\"\nexit \"${STUB_EXIT:-0}\"\n"
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil { // #nosec G306 -- an executable stub
			t.Fatal(err)
		}
	}
	return dir
}

// TestCloudAuditScripts: an audit passes only when every listing ran and
// came back empty. A resource left, or a listing that failed, is an error.
func TestCloudAuditScripts(t *testing.T) {
	for cloud, c := range map[string]struct {
		tool string
		env  []string
		asks []string
	}{
		"gcp": {"gcloud", []string{"PROJECT=demo-project", "NAME=demo"}, []string{
			"run services list", "sql instances list", "secrets list", "artifacts repositories list", "iam service-accounts list", "--project demo-project",
		}},
		"azure": {"az", []string{"NAME=demo"}, []string{
			"group list --query [?name=='demo'].name", "ME_demo-environment", "resource list", "postgres flexible-server list",
		}},
		"aws": {"aws", []string{"NAME=demo", "REGION=eu-west-1"}, []string{
			"ecs list-services --cluster demo", "ecs describe-clusters", "elbv2 describe-load-balancers", "elbv2 describe-target-groups",
			"cloudfront list-distributions", "cloudfront list-vpc-origins", "rds describe-db-instances", "rds describe-db-snapshots",
			"ec2 describe-nat-gateways", "ec2 describe-addresses", "ec2 describe-network-interfaces", "ec2 describe-security-groups",
			"ec2 describe-vpcs", "ssm describe-parameters", "iam list-roles", "logs describe-log-groups", "--region eu-west-1",
		}},
	} {
		script := "deploy/platforms/" + cloud + "/audit.sh"
		dir := answering(t, c.tool)
		out, err := runScript(t, script, dir, c.env)
		if err != nil || !strings.Contains(out, "Nothing of demo is left") {
			t.Fatalf("%s: an empty account did not pass: %v\n%s", cloud, err, out)
		}
		calls, _ := os.ReadFile(filepath.Join(dir, "calls.log")) // #nosec G304 -- test directory
		for _, ask := range c.asks {
			if !strings.Contains(string(calls), ask) {
				t.Fatalf("%s: the audit never asked for %q:\n%s", cloud, ask, calls)
			}
		}
		for _, line := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
			for _, verb := range []string{" delete", " remove", " create", " update", " put-", " set-"} {
				if strings.Contains(line, verb) {
					t.Fatalf("%s: the audit must only read, it ran %q", cloud, line)
				}
			}
		}
		if out, err := runScript(t, script, answering(t, c.tool), append([]string{"STUB_OUTPUT=leftover-1"}, c.env...)); err == nil || !strings.Contains(out, "LEFT") || !strings.Contains(out, "leftover-1") {
			t.Fatalf("%s: a resource left was not reported: %v\n%s", cloud, err, out)
		}
		if out, err := runScript(t, script, answering(t, c.tool), append([]string{"STUB_EXIT=1", "STUB_OUTPUT=AccessDenied"}, c.env...)); err == nil || !strings.Contains(out, "FAIL") {
			t.Fatalf("%s: a listing that failed passed as empty: %v\n%s", cloud, err, out)
		}
	}
	dir := answering(t, "gcloud")
	if out, err := runScript(t, "deploy/platforms/gcp/audit.sh", dir, nil); err == nil || !strings.Contains(out, "PROJECT") {
		t.Fatalf("no project: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "calls.log")); err == nil {
		t.Fatal("gcloud ran without a project")
	}
}

// TestVerifyScript runs deploy/platforms/verify.sh against a server that
// answers like the gateway, then against ones that each break one check.
func TestVerifyScript(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl is not installed")
	}
	secrets := t.TempDir()
	tokens, _ := generateSecrets(t, secrets)
	gateway := func(broken string) *httptest.Server {
		mux := http.NewServeMux()
		ok := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }
		mux.HandleFunc("GET /health/ready", ok)
		mux.HandleFunc("GET /health/live", ok)
		mux.HandleFunc("GET /ui/", ok)
		mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
			if broken != "open-api" && r.Header.Get("Authorization") != "Bearer "+tokens["CLIENT_TOKEN"] {
				w.WriteHeader(http.StatusUnauthorized)
			}
		})
		mux.HandleFunc("POST /api/admin/login", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Token string `json:"token"`
			}
			if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Token) < 16 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if in.Token != tokens["ADMIN_TOKEN"] && broken != "any-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "gateway_admin", Value: "session", Path: "/", HttpOnly: true})
		})
		mux.HandleFunc("GET /api/admin/session", func(w http.ResponseWriter, r *http.Request) {
			_, err := r.Cookie("gateway_admin")
			_, _ = w.Write([]byte(`{"authenticated":` + map[bool]string{true: "true", false: "false"}[err == nil && broken != "no-session"] + `}`))
		})
		server := httptest.NewServer(mux)
		t.Cleanup(server.Close)
		return server
	}
	run := func(broken string) (string, error) {
		out, err := runScript(t, "deploy/platforms/verify.sh", t.TempDir(), []string{"VERIFY_WAIT=0"}, gateway(broken).URL+"/", secrets)
		for name, token := range tokens {
			if strings.Contains(out, token) {
				t.Fatalf("%s reached the output", name)
			}
		}
		return out, err
	}
	if out, err := run(""); err != nil || strings.Contains(out, "FAIL") || strings.Count(out, "ok ") != 9 {
		t.Fatalf("a working gateway did not pass its nine checks: %v\n%s", err, out)
	}
	// A gateway still starting answers 503 at first: the script waits for it.
	starting := 1
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health/ready", func(w http.ResponseWriter, _ *http.Request) {
		if starting > 0 {
			starting--
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	slow := httptest.NewServer(mux)
	t.Cleanup(slow.Close)
	if out, _ := runScript(t, "deploy/platforms/verify.sh", t.TempDir(), []string{"VERIFY_WAIT=30"}, slow.URL, secrets); !strings.Contains(out, "ok    /health/ready: 200") {
		t.Fatalf("the script did not wait for a starting gateway:\n%s", out)
	}
	for broken, line := range map[string]string{
		"open-api":   "FAIL  /v1/models without a key: 200, want 401",
		"any-token":  "FAIL  console sign-in with a wrong token: 200, want 401",
		"no-session": "FAIL  the session is not authenticated",
	} {
		if out, err := run(broken); err == nil || !strings.Contains(out, line) {
			t.Fatalf("%s was not caught: %v\n%s", broken, err, out)
		}
	}
	// After a setup-token deploy there is no client token yet: its check is
	// skipped, every other one still runs.
	setup := t.TempDir()
	if err := os.WriteFile(filepath.Join(setup, "tokens.env"), []byte("ADMIN_TOKEN="+tokens["ADMIN_TOKEN"]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runScript(t, "deploy/platforms/verify.sh", t.TempDir(), []string{"VERIFY_WAIT=0"}, gateway("").URL, setup); err != nil || strings.Contains(out, "FAIL") || strings.Count(out, "ok ") != 8 || !strings.Contains(out, "skip  /v1/models with a client token") {
		t.Fatalf("a setup-token deploy without a client token: %v\n%s", err, out)
	}
	// A work directory that cannot be made stops the script instead of
	// reporting every check as failed.
	if out, err := runScript(t, "deploy/platforms/verify.sh", t.TempDir(), []string{"VERIFY_WAIT=0", "TMPDIR=/nonexistent-m7gtw"}, gateway("").URL, secrets); err == nil || !strings.Contains(out, "cannot create a work directory") || strings.Contains(out, "FAIL") {
		t.Fatalf("an unusable TMPDIR: %v\n%s", err, out)
	}
	if out, err := runScript(t, "deploy/platforms/verify.sh", t.TempDir(), nil, "http://127.0.0.1:9", t.TempDir()); err == nil || !strings.Contains(out, "tokens.env is missing") {
		t.Fatalf("a missing tokens.env: %v\n%s", err, out)
	}
}

// withDocsPage adds the hosted platforms documentation page when the tree
// carries it: the documentation lives in the private repository, and the
// public tree has the README alone.
func withDocsPage(readme string) []string {
	pages := []string{readme}
	if _, err := os.Stat(filepath.Join(root, "docs/hosted-platforms.md")); err == nil {
		pages = append(pages, "docs/hosted-platforms.md")
	}
	return pages
}
