package realcall

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/m7gtw/gateway/internal/config"
)

// The directories no Go test of the repository lives in.
var skippedDirs = map[string]bool{".git": true, "node_modules": true, "testdata": true, "vendor": true}

func walkFiles(fsys fs.FS, keep func(string) bool, visit func(string, []byte)) error {
	return fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != "." && skippedDirs[d.Name()] && !keep(p+"/") {
				return fs.SkipDir
			}
			return nil
		}
		if !keep(p) {
			return nil
		}
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		visit(p, raw)
		return nil
	})
}

var (
	envRead        = regexp.MustCompile(`os\.(?:Getenv|LookupEnv)\(\s*"([A-Za-z0-9_]+)"\s*\)`)
	envReadByField = regexp.MustCompile(`os\.(?:Getenv|LookupEnv)\([^)"]*(?i:keyenv)\b`)
	paidSkip       = regexp.MustCompile(`(?i)\.Skipf?\(.*(?:costs money|paid|real provider|real call)`)
	keyShapedName  = regexp.MustCompile(`(?:^|_)(?:API_KEY|API_TOKEN|ACCESS_KEY_ID|SECRET_ACCESS_KEY)$`)
	realOptIn      = regexp.MustCompile(`(?:^|_)REAL(?:_|$)`)
)

// providerKeyNames are the variables a provider credential lives in: every
// preset's key variable and every name shaped like one.
func providerKeyNames() map[string]bool {
	names := map[string]bool{}
	for _, p := range config.ProviderPresets() {
		if p.KeyEnv != "" {
			names[p.KeyEnv] = true
		}
	}
	return names
}

// directKeyReads lists the test files that reach a provider credential
// without a Session: reading a key variable or the keys file themselves.
// Every paid call goes through Start, which enforces the task's ceiling, so a
// test that reads a key directly is a call outside the ceiling.
func directKeyReads(fsys fs.FS, keyNames map[string]bool) []string {
	var found []string
	isTest := func(p string) bool {
		return strings.HasSuffix(p, "_test.go") && !strings.HasPrefix(p, "internal/realcall/")
	}
	err := walkFiles(fsys, isTest, func(p string, raw []byte) {
		text := string(raw)
		for i, line := range strings.Split(text, "\n") {
			at := func(why string) { found = append(found, p+":"+itoa(i+1)+": "+why) }
			if strings.Contains(line, KeysFileEnv) {
				at("reads the keys file itself")
			}
			for _, m := range envRead.FindAllStringSubmatch(line, -1) {
				if keyNames[m[1]] || keyShapedName.MatchString(m[1]) {
					at("reads " + m[1] + " itself")
				}
				// The gate's runner refuses every GATEWAY_TEST_REAL_ variable;
				// a real-call switch under another name would pass it.
				if realOptIn.MatchString(m[1]) && !strings.HasPrefix(m[1], realPrefix) {
					at("reads the real-call variable " + m[1] + " outside " + realPrefix)
				}
			}
			if envReadByField.MatchString(line) {
				at("reads a provider's key variable itself")
			}
			if paidSkip.MatchString(line) {
				at("decides on its own whether to spend")
			}
		}
	})
	if err != nil {
		found = append(found, "walk: "+err.Error())
	}
	return found
}

// realPrefix is the prefix the gate's runner refuses (scripts/test_services.py).
const realPrefix = "GATEWAY_TEST_REAL_"

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// orphanRecordings lists recordings no test of their package can replay: an
// unreadable file, a name that is not its test's, or a test that does not
// exist.
func orphanRecordings(fsys fs.FS) []string {
	recordings := map[string][]string{}
	tests := map[string]string{}
	keep := func(p string) bool {
		return strings.HasSuffix(p, "_test.go") || strings.HasSuffix(p, "/testdata/") || strings.Contains(p, "/testdata/recordings/")
	}
	err := walkFiles(fsys, keep, func(p string, raw []byte) {
		if strings.HasSuffix(p, "_test.go") {
			tests[path.Dir(p)] += string(raw)
			return
		}
		if strings.HasSuffix(p, ".json") && path.Base(path.Dir(p)) == "recordings" && path.Base(path.Dir(path.Dir(p))) == "testdata" {
			pkg := path.Dir(path.Dir(path.Dir(p)))
			recordings[pkg] = append(recordings[pkg], p)
		}
	})
	var found []string
	if err != nil {
		found = append(found, "walk: "+err.Error())
	}
	for pkg, files := range recordings {
		for _, p := range files {
			raw, _ := fs.ReadFile(fsys, p)
			var c cassette
			if json.Unmarshal(raw, &c) != nil || c.Format != recordingFormat || c.Test == "" || len(c.Interactions) == 0 {
				found = append(found, p+": unreadable or empty recording")
				continue
			}
			if path.Base(recordingPath(c.Test)) != path.Base(p) {
				found = append(found, p+": recording of "+c.Test+" under another name")
				continue
			}
			top, _, _ := strings.Cut(c.Test, "/")
			if !regexp.MustCompile(`(?m)^func ` + regexp.QuoteMeta(top) + `\(`).MatchString(tests[pkg]) {
				found = append(found, p+": no test "+top+" in "+pkg)
			}
		}
	}
	sort.Strings(found)
	return found
}

func repositoryFS(t *testing.T) fs.FS {
	root, err := repositoryRoot()
	if err != nil {
		t.Fatal(err)
	}
	return os.DirFS(root)
}

// Every test that spends provider money gets its key and its client from a
// Session, so the task's ceiling holds for every paid call.
func TestPaidCallsGoThroughTheSession(t *testing.T) {
	if found := directKeyReads(repositoryFS(t), providerKeyNames()); len(found) > 0 {
		t.Fatalf("tests that read a provider key themselves, outside the spend ceiling (use realcall.Start and Session.Key):\n%s", strings.Join(found, "\n"))
	}
}

func TestDirectKeyReadsAreFound(t *testing.T) {
	names := map[string]bool{"HF_TOKEN": true}
	fsys := fstest.MapFS{
		"internal/a/a_test.go":        {Data: []byte("x := os.Getenv(\"OPENAI_API_KEY\")\n")},
		"internal/a/b_test.go":        {Data: []byte("v, ok := os.LookupEnv(\"HF_TOKEN\")\n")},
		"internal/a/c_test.go":        {Data: []byte("if os.Getenv(p.APIKeyEnv) == \"\" {\n")},
		"internal/a/d_test.go":        {Data: []byte("path := os.Getenv(\"GATEWAY_TEST_REAL_KEYS_FILE\")\n")},
		"internal/a/f_test.go":        {Data: []byte("if os.Getenv(\"GATEWAY_COST_SURFACES_REAL_OPENAI\") != \"1\" {\nos.Getenv(\"GATEWAY_TEST_REAL_TOPICS_ENGINE\")\nos.Getenv(\"GATEWAY_TEST_REALTIME_MODEL\")\n")},
		"internal/a/e_test.go":        {Data: []byte("\tt.Skip(\"set X=1 to call the real API (costs money)\")\nif os.Getenv(keyEnv) == \"\" {\n")},
		"internal/a/clean_test.go":    {Data: []byte("t.Setenv(\"OPENAI_API_KEY\", key)\nos.Getenv(\"GATEWAY_TEST_DATABASE_URL\")\nos.Getenv(\"HF_TOKENIZER\")\n")},
		"internal/a/product.go":       {Data: []byte("os.Getenv(\"OPENAI_API_KEY\")\n")},
		"internal/realcall/x_test.go": {Data: []byte("os.Getenv(\"OPENAI_API_KEY\")\n")},
		"web/node_modules/z_test.go":  {Data: []byte("os.Getenv(\"OPENAI_API_KEY\")\n")},
	}
	want := []string{
		"internal/a/a_test.go:1: reads OPENAI_API_KEY itself",
		"internal/a/b_test.go:1: reads HF_TOKEN itself",
		"internal/a/c_test.go:1: reads a provider's key variable itself",
		"internal/a/d_test.go:1: reads the keys file itself",
		"internal/a/e_test.go:1: decides on its own whether to spend",
		"internal/a/e_test.go:2: reads a provider's key variable itself",
		"internal/a/f_test.go:1: reads the real-call variable GATEWAY_COST_SURFACES_REAL_OPENAI outside GATEWAY_TEST_REAL_",
	}
	if got := directKeyReads(fsys, names); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("found:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The session's own switches carry the prefix the gate's runner refuses, so
// a gate run in a shell set up for a live run fails instead of paying.
func TestSessionSwitchesCarryTheRefusedPrefix(t *testing.T) {
	for _, name := range []string{ModeEnv, TaskEnv, CeilingEnv, LedgerDirEnv, KeysFileEnv} {
		if !strings.HasPrefix(name, realPrefix) {
			t.Errorf("%s is outside %s", name, realPrefix)
		}
	}
	raw, err := os.ReadFile("../../scripts/test_services.py")
	if err != nil || !strings.Contains(string(raw), `key.startswith("`+realPrefix+`")`) {
		t.Fatalf("the gate's runner no longer refuses %s: %v", realPrefix, err)
	}
}

// A recording is replayed by its test or it goes: an orphan is a recording
// no run checks any more.
func TestEveryRecordingHasItsTest(t *testing.T) {
	if found := orphanRecordings(repositoryFS(t)); len(found) > 0 {
		t.Fatalf("recordings no test replays:\n%s", strings.Join(found, "\n"))
	}
}

func TestOrphanRecordingsAreFound(t *testing.T) {
	recording := func(test string) []byte {
		raw, _ := json.Marshal(cassette{Format: recordingFormat, Test: test, Interactions: []interaction{{Key: "k", Request: []string{"GET https://p.invalid"}, Response: answer{Status: 200}}}})
		return raw
	}
	fsys := fstest.MapFS{
		"internal/a/a_test.go":                                {Data: []byte("package a\n\nfunc TestKept(t *testing.T) {}\nfunc TestSub(t *testing.T) {}\n")},
		"internal/a/testdata/recordings/TestKept.json":        {Data: recording("TestKept")},
		"internal/a/testdata/recordings/TestSub__speech.json": {Data: recording("TestSub/speech")},
		"internal/a/testdata/recordings/TestGone.json":        {Data: recording("TestGone")},
		"internal/a/testdata/recordings/TestRenamed.json":     {Data: recording("TestKept")},
		"internal/a/testdata/recordings/TestEmpty.json":       {Data: []byte(`{"format":1,"test":"TestEmpty","interactions":[]}`)},
		"internal/b/testdata/recordings/TestKept.json":        {Data: recording("TestKept")},
	}
	want := []string{
		"internal/a/testdata/recordings/TestEmpty.json: unreadable or empty recording",
		"internal/a/testdata/recordings/TestGone.json: no test TestGone in internal/a",
		"internal/a/testdata/recordings/TestRenamed.json: recording of TestKept under another name",
		"internal/b/testdata/recordings/TestKept.json: no test TestKept in internal/b",
	}
	if got := orphanRecordings(fsys); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("found:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
