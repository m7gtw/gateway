// Command refresh-codex-catalog vendors the four pinned upstream inputs for the model picker.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"time"

	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

const vendorDir = "internal/gateway/third_party/codex"
const repository = "https://github.com/openai/codex"
const maxBytes = 4 << 20

var tagPattern = regexp.MustCompile(`^rust-v[0-9]+\.[0-9]+\.[0-9]+$`)
var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

var inputs = []struct{ name, path string }{
	{"models.json", "codex-rs/models-manager/models.json"},
	{"prompt.md", "codex-rs/models-manager/prompt.md"},
	{"LICENSE", "LICENSE"},
	{"NOTICE", "NOTICE"},
}

type record struct {
	Path string `json:"path"`
	URL  string `json:"url"`
	SHA  string `json:"sha256"`
}
type source struct {
	Repository string            `json:"repository"`
	License    string            `json:"license"`
	Tag        string            `json:"tag"`
	Commit     string            `json:"commit"`
	Files      map[string]record `json:"files"`
}

func rawURL(commit, path string) string {
	return "https://raw.githubusercontent.com/openai/codex/" + commit + "/" + path
}

func verify(root *os.Root) (source, error) {
	var s source
	data, err := fs.ReadFile(root.FS(), "SOURCE.json")
	if err != nil {
		return s, err
	}
	if err = json.Unmarshal(data, &s); err != nil {
		return s, err
	}
	if s.Repository != repository || s.License != "Apache-2.0" || !tagPattern.MatchString(s.Tag) || !commitPattern.MatchString(s.Commit) || len(s.Files) != len(inputs) {
		return s, errors.New("invalid catalog source or file inventory")
	}
	for _, in := range inputs {
		f := s.Files[in.name]
		data, err := fs.ReadFile(root.FS(), in.name)
		if err != nil {
			return s, err
		}
		if f.Path != in.path || f.URL != rawURL(s.Commit, in.path) || fmt.Sprintf("%x", sha256.Sum256(data)) != f.SHA {
			return s, fmt.Errorf("%s differs from its recorded source", in.name)
		}
	}
	return s, nil
}

func download(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	for attempt := 0; attempt < 3; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := client.Do(req) // #nosec G704 -- immutable HTTPS origin, validated commit and four constant paths.
		if err != nil {
			return nil, err
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
		closeErr := resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("download %s: %s", url, resp.Status)
		}
		if len(data) > maxBytes || resp.ContentLength > maxBytes {
			return nil, fmt.Errorf("download %s exceeds %d bytes", url, maxBytes)
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return nil, readErr
		}
		if readErr == nil && resp.ContentLength == int64(len(data)) {
			return data, nil
		}
	}
	return nil, fmt.Errorf("download %s did not match its declared length in three attempts", url)
}

// Stage the entire replacement before publishing. Preserve other files in the vendor directory.
// An interrupted or failed recovery leaves the originals in the named staging directory.
func install(root *os.Root, files map[string][]byte) error {
	const staging = ".catalog-refresh"
	if err := root.Mkdir(staging, 0700); err != nil {
		return fmt.Errorf("reserve %s (an interrupted refresh keeps its originals here): %w", staging, err)
	}
	clean := true
	defer func() {
		if clean {
			_ = root.RemoveAll(staging)
		}
	}()
	names := make([]string, 0, len(inputs)+1)
	for _, in := range inputs {
		names = append(names, in.name)
	}
	names = append(names, "SOURCE.json")
	for _, n := range names {
		if err := root.WriteFile(staging+"/new-"+n, files[n], 0600); err != nil {
			return err
		}
		if err := root.Chmod(staging+"/new-"+n, 0644); err != nil {
			return err
		}
	}
	var installed []string
	originals := map[string]bool{}
	var installErr error
	for _, n := range names {
		info, err := root.Lstat(n)
		if err == nil {
			if !info.Mode().IsRegular() {
				installErr = fmt.Errorf("%s is not a regular file", n)
				break
			}
			if err = root.Rename(n, staging+"/original-"+n); err != nil {
				installErr = err
				break
			}
			originals[n] = true
		} else if !errors.Is(err, fs.ErrNotExist) {
			installErr = err
			break
		}
		installed = append(installed, n)
		if err = root.Rename(staging+"/new-"+n, n); err != nil {
			installErr = err
			break
		}
	}
	if installErr == nil {
		return nil
	}
	for i := len(installed) - 1; i >= 0; i-- {
		n := installed[i]
		var err error
		if originals[n] {
			err = root.Rename(staging+"/original-"+n, n)
		} else {
			err = root.Remove(n)
			if errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		}
		if err != nil {
			clean = false
			installErr = errors.Join(installErr, err)
		}
	}
	return installErr
}

func refresh(ctx context.Context, root *os.Root, client *http.Client, tag, commit string) error {
	if !tagPattern.MatchString(tag) || !commitPattern.MatchString(commit) {
		return errors.New("expected --tag rust-vX.Y.Z and --commit a 40-character SHA")
	}
	s := source{repository, "Apache-2.0", tag, commit, map[string]record{}}
	files := map[string][]byte{}
	for _, in := range inputs {
		url := rawURL(commit, in.path)
		data, err := download(ctx, client, url)
		if err != nil {
			return err
		}
		files[in.name] = data
		s.Files[in.name] = record{in.path, url, fmt.Sprintf("%x", sha256.Sum256(data))}
	}
	var catalog struct {
		Models *[]struct {
			Slug *string `json:"slug"`
		} `json:"models"`
	}
	if err := json.Unmarshal(files["models.json"], &catalog); err != nil {
		return err
	}
	if catalog.Models == nil {
		return errors.New("missing models list")
	}
	for i, m := range *catalog.Models {
		if m.Slug == nil {
			return fmt.Errorf("missing models[%d].slug", i)
		}
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	files["SOURCE.json"] = append(b, '\n')
	return install(root, files)
}

func execute(check bool, tag, commit string) (source, error) {
	dir, err := publicfiles.CheckoutRoot(".")
	if err != nil {
		return source{}, err
	}
	checkout, err := os.OpenRoot(dir)
	if err != nil {
		return source{}, err
	}
	defer checkout.Close()
	if !check {
		if err = checkout.MkdirAll(vendorDir, 0755); err != nil {
			return source{}, err
		}
	}
	root, err := checkout.OpenRoot(vendorDir)
	if err != nil {
		return source{}, err
	}
	defer root.Close()
	if !check {
		client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if err = refresh(context.Background(), root, client, tag, commit); err != nil {
			return source{}, err
		}
	}
	return verify(root)
}

func run(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("refresh-codex-catalog", flag.ContinueOnError)
	f.SetOutput(stderr)
	check := f.Bool("check", false, "verify the vendored files offline")
	tag := f.String("tag", "", "upstream rust-vX.Y.Z release")
	commit := f.String("commit", "", "immutable 40-character commit")
	if err := f.Parse(args); err != nil {
		return 2
	}
	if f.NArg() != 0 || (!*check && (!tagPattern.MatchString(*tag) || !commitPattern.MatchString(*commit))) {
		f.Usage()
		return 2
	}
	result, err := execute(*check, *tag, *commit)
	if err == nil {
		fmt.Fprintf(stdout, "refresh-codex-catalog: %d vendored files match %s (%s)\n", len(result.Files), result.Tag, result.Commit)
		return 0
	}
	fmt.Fprintln(stderr, "refresh-codex-catalog:", err)
	return 1
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
