package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type request struct {
	Args    []string
	Notes   string
	Digests map[string]string
}
type reply struct {
	Out, Diag string
	Code      int
}

// The subprocess acts as gh using only the test's loopback peer. Read the
// actual attachment paths passed by the publisher, exactly when gh would.
func TestFixtureGH(t *testing.T) {
	if os.Getenv("M7_FIXTURE_GH") != "1" {
		return
	}
	separator := slices.Index(os.Args, "--")
	if separator < 0 || separator+1 == len(os.Args) {
		t.Fatal("fixture expected gh arguments after --")
	}
	args := os.Args[separator+1:]
	req := request{Args: args, Digests: map[string]string{}}
	if len(args) > 2 && args[0] == "release" && args[1] == "create" {
		idx := slices.Index(args, "--notes-file")
		if idx < 0 || idx+1 >= len(args) {
			os.Exit(2)
		}
		b, err := os.ReadFile(args[idx+1])
		if err != nil {
			os.Exit(2)
		}
		req.Notes = string(b)
		for _, arg := range args[idx+2:] {
			if strings.HasPrefix(arg, "--") {
				continue
			}
			b, err := os.ReadFile(arg)
			if err != nil {
				os.Exit(2)
			}
			req.Digests[filepath.Base(arg)] = sum(b)
		}
	}
	address, err := url.Parse(os.Getenv("M7_FIXTURE_PEER"))
	if err != nil || address.Scheme != "http" || !net.ParseIP(address.Hostname()).IsLoopback() {
		os.Exit(2)
	}
	b, err := json.Marshal(req)
	if err != nil {
		os.Exit(2)
	}
	client := http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Post(address.String(), "application/json", bytes.NewReader(b))
	if err != nil {
		os.Exit(2)
	}
	var ans reply
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&ans) != nil {
		os.Exit(2)
	}
	_ = res.Body.Close()
	fmt.Fprint(os.Stdout, ans.Out)
	fmt.Fprint(os.Stderr, ans.Diag)
	os.Exit(ans.Code)
}
func TestPublishHTTPFixture(t *testing.T) {
	f := newFixture(t, "signed")
	var received []request
	var mu sync.Mutex
	snapshot := func() []request { mu.Lock(); defer mu.Unlock(); return slices.Clone(received) }
	tagged := strings.Repeat("b", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q request
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			http.Error(w, "invalid", 400)
			return
		}
		mu.Lock()
		received = append(received, q)
		count := len(received)
		mu.Unlock()
		ans := reply{}
		switch {
		case slices.Equal(q.Args, []string{"release", "view", tag, "--repo", repo, "--json", "tagName"}):
			if count > 1 {
				ans.Out = "{\"tagName\":\"v1.2.3\"}"
				break
			}
			// A verified private copy must survive a change to the original file.
			if err := os.WriteFile(filepath.Join(f.dir, "SHA256SUMS"), []byte("changed after verification"), 0600); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			ans.Diag = "release not found"
			ans.Code = 1
		case slices.Equal(q.Args, []string{"api", "repos/" + repo + "/git/ref/tags/" + tag}):
			ans.Out = fmt.Sprintf(`{"ref":"refs/tags/%s","object":{"type":"tag","sha":"%s"}}`, tag, tagged)
		case slices.Equal(q.Args, []string{"api", "repos/" + repo + "/git/tags/" + tagged}):
			ans.Out = fmt.Sprintf(`{"sha":"%s","object":{"type":"commit","sha":"%s"}}`, tagged, revision)
		case len(q.Args) > 2 && q.Args[0] == "release" && q.Args[1] == "create":
			ans.Out = "https://example.invalid/releases/tag/" + tag
		default:
			http.Error(w, "unexpected request", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(ans)
	}))
	defer server.Close()
	bin := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(bin, "gh")
	if err := os.WriteFile(shim, []byte("#!/bin/sh\nexec \"$M7_FIXTURE_BIN\" -test.run='^TestFixtureGH$' -- \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("M7_FIXTURE_GH", "1")
	t.Setenv("M7_FIXTURE_BIN", exe)
	t.Setenv("M7_FIXTURE_PEER", server.URL)
	t.Setenv("PATH", bin)
	args := append(f.command("create"), "--assets", f.dir, "--commit", revision, "--record-sha256", f.save(t))
	out, err := cli(t, commandGH, args...)
	if err != nil {
		t.Fatal(err)
	}
	calls := snapshot()
	if out != "https://example.invalid/releases/tag/"+tag+"\n" || len(calls) != 4 {
		t.Fatalf("unexpected publish result %q, %d calls", out, len(calls))
	}
	created := calls[3]
	prefix := []string{"release", "create", tag, "--repo", repo, "--verify-tag", "--title", "m7gtw 1.2.3", "--notes-file"}
	if len(created.Args) != len(prefix)+2+16 || !slices.Equal(created.Args[:len(prefix)], prefix) || created.Args[len(prefix)+1] != "--latest" {
		t.Fatal(created.Args)
	}
	want, err := cli(t, forbidden(t), f.command("body")...)
	if err != nil || created.Notes != want {
		t.Fatalf("notes changed: %v", err)
	}
	if len(created.Digests) != 16 || len(f.files) != 16 {
		t.Fatal("incomplete signed inventory")
	}
	var names []string
	for _, path := range created.Args[len(prefix)+2:] {
		name := filepath.Base(path)
		names = append(names, name)
		if filepath.Dir(path) == f.dir || created.Digests[name] != f.files[name] {
			t.Fatal(name)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("temporary upload retained", path)
		}
	}
	if !slices.IsSorted(names) {
		t.Fatal(names)
	}
	put(t, filepath.Join(f.dir, "SHA256SUMS"), []byte("fixture bytes for SHA256SUMS\n"))
	if _, err := cli(t, commandGH, args...); err == nil || !strings.Contains(err.Error(), "already exists") || len(snapshot()) != 5 {
		t.Fatal("duplicate publish", err, len(snapshot()))
	}
}
func TestReleaseRefusal(t *testing.T) {
	f := newFixture(t, "")
	for _, tc := range []struct {
		name, out, diag string
		err             error
	}{
		{"already exists", "{}", "", nil}, {"credentials", "", "HTTP 401: Bad credentials", errors.New("1")}, {"ambiguous", "", "HTTP 403: release not found", errors.New("1")}, {"conflicting output", "partial", "release not found", errors.New("1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			gh := func(_ context.Context, args ...string) (string, string, error) {
				calls++
				if args[1] != "view" {
					t.Fatal(args)
				}
				return tc.out, tc.diag, tc.err
			}
			if _, err := cli(t, gh, f.command("create")...); err == nil || calls != 1 {
				t.Fatal(err, calls)
			}
		})
	}
	for _, raw := range []string{`{}`, `{"ref":"refs/heads/v1.2.3","object":{"type":"commit","sha":"` + revision + `"}}`, `{"ref":"refs/tags/v1.2.3","object":{"type":"commit","sha":"` + strings.Repeat("0", 40) + `"}}`, `{"ref":"refs/tags/v1.2.3","object":{"type":"blob","sha":"` + revision + `"}}`} {
		gh := func(_ context.Context, args ...string) (string, string, error) {
			if args[0] == "api" {
				return raw, "", nil
			}
			if args[1] == "view" {
				return "", "release not found", errors.New("1")
			}
			t.Fatal(args)
			return "", "", nil
		}
		if _, err := cli(t, gh, append(f.command("create"), "--commit", revision)...); err == nil {
			t.Fatal("accepted remote response", raw)
		}
	}
}
func TestRCAndChangeLog(t *testing.T) {
	f := newFixture(t, "")
	if err := os.Remove(filepath.Join(f.root, "release", "notes", tag+".md")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tag, notes string
		flags      []string
	}{{tag, "- stable\n", []string{"--latest"}}, {"v1.2.3-rc.1", "- next\n", []string{"--prerelease", "--latest=false"}}} {
		calls := 0
		gh := func(_ context.Context, args ...string) (string, string, error) {
			calls++
			if args[1] == "view" {
				return "", "release not found", errors.New("status 1")
			}
			b, err := os.ReadFile(args[slices.Index(args, "--notes-file")+1])
			if err != nil || string(b) != tc.notes {
				t.Fatal(err, string(b))
			}
			if !slices.Equal(args[len(args)-len(tc.flags):], tc.flags) {
				t.Fatal(args)
			}
			return "", "upload failed", errors.New("1")
		}
		err := run(t.Context(), []string{"create", "--root", f.root, "--repo", repo, "--tag", tc.tag}, gh, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "upload failed") || calls != 2 {
			t.Fatal(err, calls)
		}
	}
}

// gh API responses include JSON-escaped release notes. A real subprocess
// writing a legitimate large response must not truncate it at a diagnostic cap.
func TestLargeAPIResponseAndDiagnosticLimit(t *testing.T) {
	bin := t.TempDir()
	mustWrite := func(name, text string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	raw := strings.Repeat("release notes ", 8192)
	mustWrite("reply", raw, 0600)
	mustWrite("gh", "#!/bin/sh\ncase \"$1\" in api) /bin/cat \"$REPLY\";; *) /bin/cat \"$REPLY\" >&2; exit 1;; esac\n", 0700)
	t.Setenv("REPLY", filepath.Join(bin, "reply"))
	t.Setenv("PATH", bin)
	out, _, err := commandGH(t.Context(), "api", "fixture")
	if err != nil || out != strings.TrimSpace(raw) {
		t.Fatal("large API response", len(out), err)
	}
	_, diag, err := commandGH(t.Context(), "release", "view")
	if err == nil || !strings.Contains(diag, "exceeded") {
		t.Fatal("oversized diagnostic", err)
	}
}
