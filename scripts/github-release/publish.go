package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const uploadTimeoutSeconds = 900
const maxAttachment int64 = (1 << 30) + (64 << 20)

type gitHub func(context.Context, ...string) (string, string, error)
type limitedOutput struct {
	strings.Builder
	truncated bool
	limit     int
}

func (w *limitedOutput) Write(p []byte) (int, error) {
	n := len(p)
	left := w.limit - w.Len()
	if n > left {
		w.truncated = true
	}
	if left > 0 {
		_, _ = w.Builder.Write(p[:min(left, n)])
	}
	return n, nil
}
func commandGH(ctx context.Context, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, "gh", args...) // #nosec G204 -- the fixed gh commands use validated repository, digest and tag arguments.
	out, diag := limitedOutput{limit: 64 << 10}, limitedOutput{limit: 64 << 10}
	if len(args) > 0 && args[0] == "api" {
		// Each input byte can occupy six characters in JSON string escaping.
		out.limit = 6*int(maxText) + (1 << 20)
	}
	cmd.Stdout = &out
	cmd.Stderr = &diag
	err := cmd.Run()
	if out.truncated || diag.truncated {
		return "", "GitHub response exceeded the limit", errors.New("oversized GitHub response")
	}
	return strings.TrimSpace(out.String()), strings.TrimSpace(diag.String()), err
}
func remoteCommit(ctx context.Context, gh gitHub, repo, tag string) (string, error) {
	// Resolve the exact tag ref, including annotated tags. The commits endpoint
	// also accepts branch names and would not establish that this ref is a tag.
	endpoint := "repos/" + repo + "/git/ref/tags/" + tag
	var previous string
	for range 8 {
		raw, _, err := gh(ctx, "api", endpoint)
		if err != nil {
			return "", errors.New("cannot resolve the remote release tag")
		}
		o, err := objectOf([]byte(raw))
		if err != nil {
			return "", err
		}
		if previous == "" && stringField(o, "ref") != "refs/tags/"+tag || previous != "" && stringField(o, "sha") != previous {
			return "", errors.New("remote tag response identifies another object")
		}
		target, err := objectOf(o["object"])
		if err != nil {
			return "", err
		}
		hash := stringField(target, "sha")
		if !commitRE.MatchString(hash) {
			return "", errors.New("invalid remote tag object")
		}
		switch stringField(target, "type") {
		case "commit":
			return hash, nil
		case "tag":
			previous = hash
			endpoint = "repos/" + repo + "/git/tags/" + hash
		default:
			return "", errors.New("release tag does not identify a commit")
		}
	}
	return "", errors.New("release tag chain exceeds the expected depth")
}
func checkedFiles(a *releaseAssets, dir string, dest *os.Root) ([]string, error) {
	if (a == nil) != (dir == "") {
		return nil, errors.New("the record's release files and --assets go together")
	}
	if a == nil {
		return nil, nil
	}
	source, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	entries, err := fs.ReadDir(source.FS(), ".")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	var wanted []string
	for _, e := range a.Files {
		wanted = append(wanted, e.Name)
	}
	if !slices.Equal(names, wanted) {
		return nil, errors.New("the release files differ from the record")
	}
	for _, e := range a.Files {
		if err := checkOne(source, dest, e); err != nil {
			return nil, err
		}
	}
	return names, nil
}
func checkOne(src, dst *os.Root, e fileEntry) error {
	info, err := src.Lstat(e.Name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != e.Size || e.Size <= 0 || e.Size > maxAttachment {
		return fmt.Errorf("%s is not the recorded file", e.Name)
	}
	in, err := openChecked(src, e.Name, info)
	if err != nil {
		return err
	}
	defer in.Close()
	hash := sha256.New()
	var w io.Writer = hash
	var copyFile *os.File
	if dst != nil {
		copyFile, err = dst.OpenFile(e.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		w = io.MultiWriter(copyFile, hash)
	}
	n, err := io.Copy(w, io.LimitReader(in, e.Size+1))
	if copyFile != nil {
		err = errors.Join(err, copyFile.Close())
	}
	if err != nil {
		return err
	}
	if n != e.Size || hex.EncodeToString(hash.Sum(nil)) != e.SHA {
		return fmt.Errorf("%s differs from the digest in the record", e.Name)
	}
	return nil
}

type options struct {
	tag, root, record, recordSHA, assets, repo, commit string
	final, resume                                      bool
}

func execute(ctx context.Context, gh gitHub, cmd string, opt options, w io.Writer) error {
	version, err := versionOf(opt.tag, opt.final)
	if err != nil {
		return err
	}
	if cmd == "check" {
		_, err = fmt.Fprintln(w, version)
		return err
	}
	if opt.repo != "" && !validRepo(opt.repo) || cmd == "create" && !validRepo(opt.repo) {
		return errors.New("no valid repository: pass --repo OWNER/NAME or set GITHUB_REPOSITORY")
	}
	if opt.resume && (opt.commit == "" || opt.assets == "" || opt.record == "" || opt.recordSHA == "") {
		return errors.New("--resume-verified requires --commit, --record, --record-sha256 and --assets")
	}
	if opt.commit != "" && !commitRE.MatchString(opt.commit) {
		return errors.New("invalid expected tag commit")
	}
	if opt.root == "" {
		root, err := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel").Output()
		if err != nil {
			return err
		}
		opt.root = strings.TrimSuffix(string(root), "\n")
	}
	root, err := os.OpenRoot(opt.root)
	if err != nil {
		return err
	}
	defer root.Close()
	r, err := loadRecord(opt.record, opt.recordSHA, opt.repo, opt.tag, opt.commit)
	if err != nil {
		return err
	}
	text, err := notes(root, opt.tag)
	if err != nil {
		return err
	}
	text = render(text, r, opt.repo)
	if int64(len(text)) > maxText {
		return errors.New("rendered release notes exceed the size limit")
	}
	var a *releaseAssets
	if r != nil {
		a = r.assets
	}
	if cmd == "body" {
		if opt.assets != "" {
			if _, err = checkedFiles(a, opt.assets, nil); err != nil {
				return err
			}
		}
		_, err = io.WriteString(w, text)
		return err
	}
	// gh performs upload after verifying the tag. Give it private copies whose
	// contents we checked, because a digest over a path does not pin its later bytes.
	work, err := os.MkdirTemp("", "m7gtw-release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	tmp, err := os.OpenRoot(work)
	if err != nil {
		return err
	}
	defer tmp.Close()
	files, err := checkedFiles(a, opt.assets, tmp)
	if err != nil {
		return err
	}
	if err = tmp.WriteFile("body.md", []byte(text), 0600); err != nil {
		return err
	}
	readCtx, finishRead := context.WithTimeout(ctx, 45*time.Second)
	defer finishRead()
	seen, diagnostic, err := gh(readCtx, "release", "view", opt.tag, "--repo", opt.repo, "--json", "tagName")
	if err == nil {
		if opt.resume {
			return reconcile(readCtx, gh, opt, text, a, w)
		}
		return fmt.Errorf("a release of %s already exists in %s; delete it first to re-create it", opt.tag, opt.repo)
	}
	// Only gh's exact, unambiguous missing-release message permits creation.
	if !strings.EqualFold(strings.TrimSpace(diagnostic), "release not found") || seen != "" {
		return fmt.Errorf("cannot tell whether a release of %s exists: gh release view failed", opt.tag)
	}
	if opt.commit != "" {
		resolved, err := remoteCommit(readCtx, gh, opt.repo, opt.tag)
		if err != nil {
			return err
		}
		if resolved != opt.commit {
			return errors.New("remote release tag identifies another commit")
		}
	}
	args := []string{"release", "create", opt.tag, "--repo", opt.repo, "--verify-tag", "--title", "m7gtw " + version, "--notes-file", filepath.Join(work, "body.md")}
	if strings.Contains(version, "-rc.") {
		args = append(args, "--prerelease", "--latest=false")
	} else {
		args = append(args, "--latest")
	}
	for _, n := range files {
		args = append(args, filepath.Join(work, n))
	}
	createCtx, cancel := context.WithTimeout(ctx, time.Duration(uploadTimeoutSeconds)*time.Second)
	defer cancel()
	out, msg, err := gh(createCtx, args...)
	if opt.resume {
		verifyCtx, done := context.WithTimeout(ctx, 45*time.Second)
		defer done()
		if proofErr := reconcile(verifyCtx, gh, opt, text, a, w); proofErr != nil {
			return fmt.Errorf("release publication could not be confirmed: %w", proofErr)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("gh release create failed: %.500s", msg)
	}
	_, err = fmt.Fprintln(w, out)
	return err
}
