// Command install-ci-tools installs pinned build tools from the repository's
// lock files. It runs from the repository root and needs only the Go toolchain.
package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const maxFile = 512 << 20

type releaseFile struct{ File, SHA256, Member string }
type pin struct {
	Kind, Version, Module, Package, Sum, URL string
	Files                                    map[string]releaseFile
}

func pins() (map[string]pin, error) {
	root, err := os.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	defer root.Close()
	load := func(file string) (map[string]pin, error) {
		data, err := root.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var lock struct{ Tools map[string]pin }
		if err = json.Unmarshal(data, &lock); err != nil {
			return nil, err
		}
		if lock.Tools == nil {
			return nil, fmt.Errorf("%s has no tools", file)
		}
		return lock.Tools, nil
	}
	tools, err := load("scripts/ci-tools.lock.json")
	if err != nil {
		return nil, err
	}
	security, err := load("scripts/security-inputs.lock.json")
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"gitleaks", "staticcheck"} {
		p, ok := security[name]
		if !ok {
			return nil, fmt.Errorf("security lock lacks %s", name)
		}
		tools[name] = p
	}
	return tools, nil
}

func copyBounded(out io.Writer, r io.Reader, limit int64) error {
	n, err := io.Copy(out, io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("file exceeds %d bytes", limit)
	}
	return nil
}

func extract(file *os.File, member string, out io.Writer) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if member == "" {
		return copyBounded(out, file, maxFile)
	}
	z, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer z.Close()
	tr := tar.NewReader(io.LimitReader(z, maxFile+1))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("archive lacks %q", member)
		}
		if err != nil {
			return err
		}
		if h.Name != member {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size <= 0 || h.Size > maxFile {
			return fmt.Errorf("%s is not a bounded regular file", member)
		}
		return copyBounded(out, tr, h.Size)
	}
}

var releasePath = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*$`)

func installRelease(ctx context.Context, client *http.Client, base string, entry releaseFile, work string, output *os.File) error {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || !releasePath.MatchString(entry.File) {
		return errors.New("invalid release URL or file")
	}
	want, err := hex.DecodeString(entry.SHA256)
	if err != nil || len(want) != sha256.Size {
		return errors.New("no SHA-256 for release file")
	}
	for _, segment := range strings.Split(entry.File, "/") {
		u = u.JoinPath(url.PathEscape(segment))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download returned %d", resp.StatusCode)
	}
	f, err := os.CreateTemp(work, "download-*")
	if err != nil {
		return err
	}
	defer f.Close()
	digest := sha256.New()
	if err = copyBounded(io.MultiWriter(f, digest), resp.Body, maxFile); err != nil {
		return err
	}
	if hex.EncodeToString(digest.Sum(nil)) != entry.SHA256 {
		return errors.New("download SHA-256 differs from the lock")
	}
	return extract(f, entry.Member, output)
}

var majorSuffix = regexp.MustCompile(`^v[0-9]+$`)

func installGo(p pin, work string, output *os.File) error {
	if p.Module == "" || p.Package == "" || strings.HasPrefix(p.Module, "-") || !filepath.IsLocal(p.Module) || !filepath.IsLocal(p.Package) || (p.Package != p.Module && !strings.HasPrefix(p.Package, p.Module+"/")) ||
		!strings.HasPrefix(p.Sum, "h1:") || !strings.HasPrefix(p.Version, "v") {
		return errors.New("invalid Go tool pin")
	}
	modcache := filepath.Join(work, "mod")
	bindir := filepath.Join(work, "bin")
	run := func(timeout time.Duration, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", args...) // #nosec G204 -- the subcommand is fixed and the package/version operand comes from the checked lock.
		cmd.Dir = work
		cmd.Env = append(cmd.Environ(), "GONOSUMDB=", "GONOSUMCHECK=", "GOINSECURE=", "GOPRIVATE=", "GONOPROXY=",
			"GOFLAGS=-modcacherw", "GOENV=off", "GOWORK=off", "GOTOOLCHAIN=local", "GOSUMDB=sum.golang.org",
			"GOPROXY=https://proxy.golang.org", "GOBIN="+bindir, "GOMODCACHE="+modcache)
		cmd.Stderr = os.Stderr
		return cmd.Output()
	}
	listing, err := run(15*time.Minute, "mod", "download", "-json", p.Module+"@"+p.Version)
	if err != nil {
		return err
	}
	var mod struct{ Sum string }
	if err = json.Unmarshal(listing, &mod); err != nil {
		return err
	}
	if mod.Sum != p.Sum {
		return errors.New("module checksum differs from the lock")
	}
	if _, err = run(30*time.Minute, "install", p.Package+"@"+p.Version); err != nil {
		return err
	}
	name := path.Base(p.Package)
	if majorSuffix.MatchString(name) {
		name = path.Base(path.Dir(p.Package))
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	root, err := os.OpenRoot(bindir)
	if err != nil {
		return err
	}
	defer root.Close()
	bin, err := root.Open(name)
	if err != nil {
		return err
	}
	defer bin.Close()
	return copyBounded(output, bin, maxFile)
}

func install(name string, p pin, directory, work string) error {
	staged, err := os.CreateTemp(directory, ".ci-tool-*")
	if err != nil {
		return err
	}
	defer os.Remove(staged.Name())
	// Install on the same filesystem as the target, then atomically rename.
	defer staged.Close()
	entry, hasFile := p.Files[runtime.GOOS+"/"+runtime.GOARCH]
	switch {
	case hasFile && (p.Kind == "release" || p.Kind == "go"):
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || req.URL.User != nil || len(via) >= 10 {
				return errors.New("unsafe or excessive redirects")
			}
			return nil
		}}
		base := p.URL
		if p.Kind == "go" {
			if !strings.HasPrefix(p.Module, "github.com/") || !strings.HasPrefix(p.Version, "v") {
				return errors.New("a prebuilt Go release needs a GitHub module and tag")
			}
			base = "https://" + p.Module + "/releases/download/" + p.Version
		}
		err = installRelease(ctx, client, base, entry, work, staged)
	case p.Kind == "go":
		err = installGo(p, work, staged)
	default:
		return fmt.Errorf("no pinned tool for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	if err != nil {
		return err
	}
	if err = staged.Chmod(0755); err != nil {
		return err
	}
	if err = staged.Close(); err != nil {
		return err
	}
	return os.Rename(staged.Name(), filepath.Join(directory, name))
}

func run() error {
	dir := flag.String("dir", "", "installation directory")
	flag.Parse()
	if *dir == "" || flag.NArg() == 0 {
		return errors.New("usage: install-ci-tools --dir DIR TOOL [TOOL ...]")
	}
	tools, err := pins()
	if err != nil {
		return err
	}
	for _, name := range flag.Args() {
		if _, ok := tools[name]; !ok || !filepath.IsLocal(name) || filepath.Base(name) != name {
			return fmt.Errorf("not in the lock: %s", name)
		}
	}
	if err = os.MkdirAll(*dir, 0700); err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "ci-tools-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	for _, name := range flag.Args() {
		if err = install(name, tools[name], *dir, work); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		fmt.Printf("installed %s %s\n", name, tools[name].Version)
	}
	return nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "install-ci-tools:", err)
		os.Exit(1)
	}
}
