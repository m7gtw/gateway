// Command new-ee-module scaffolds an Enterprise package and links it into
// the gateway and its two test binaries.
package main

import (
	"bytes"
	"crypto/rand"
	"embed"
	"errors"
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"text/template"
)

//go:embed *.tmpl
var source embed.FS
var templates = template.Must(template.ParseFS(source, "*.tmpl"))

const module = "github.com/m7gtw/gateway"

var wiring = []string{"cmd/gateway/main.go", "internal/gateway/ee_wiring_test.go", "api/ee_wiring_test.go"}
var packageName = regexp.MustCompile("^[a-z][a-z0-9]{1,30}$")
var flagName = regexp.MustCompile("^[a-z][a-z0-9_]{1,62}$")

type options struct{ name, flag, root string }

func parse(args []string, errOut io.Writer) (options, error) {
	var o options
	f := flag.NewFlagSet("new-ee-module", flag.ContinueOnError)
	f.SetOutput(errOut)
	f.StringVar(&o.flag, "flag", "", "Enterprise feature flag")
	f.StringVar(&o.root, "root", ".", "repository root")
	f.Usage = func() { fmt.Fprintln(errOut, "usage: new-ee-module NAME --flag FEATURE_FLAG [--root DIR]") }
	// The documented command puts the package before --flag. Allow the same
	// positional argument between or after options as well.
	for len(args) > 0 {
		if err := f.Parse(args); err != nil {
			return o, err
		}
		if f.NArg() == 0 {
			break
		}
		if o.name != "" {
			return o, errors.New("expected one package name")
		}
		o.name = f.Arg(0)
		args = f.Args()[1:]
	}
	if !packageName.MatchString(o.name) || !token.IsIdentifier(o.name) || o.name == "main" {
		return o, errors.New("expected an importable package name of 2 to 31 lowercase letters and digits, starting with a letter")
	}
	if !flagName.MatchString(o.flag) {
		return o, errors.New("the flag is lowercase snake_case")
	}
	return o, nil
}

func importsWith(name, filename string, data []byte) ([]byte, bool, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, data, parser.ImportsOnly)
	if err != nil {
		return nil, false, err
	}
	current := module + "/ee/" + name
	firstAfter, last := -1, -1
	for _, spec := range f.Imports {
		pkg, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, false, err
		}
		if pkg == current {
			if spec.Name == nil || spec.Name.Name != "_" {
				return nil, false, fmt.Errorf("%s already imports %s under another name", filename, pkg)
			}
			return data, false, nil
		}
		if spec.Name == nil || spec.Name.Name != "_" || !strings.HasPrefix(pkg, module+"/ee/") {
			continue
		}
		start := fset.PositionFor(spec.Pos(), false).Offset
		end := fset.PositionFor(spec.End(), false).Offset
		line := bytes.LastIndexByte(data[:start], '\n') + 1
		stop := bytes.IndexByte(data[end:], '\n')
		if stop < 0 || len(bytes.TrimSpace(data[line:start])) != 0 {
			continue
		}
		trailing := bytes.TrimSpace(data[end : end+stop])
		if len(trailing) > 0 && !bytes.HasPrefix(trailing, []byte("//")) {
			continue
		}
		if pkg > current && firstAfter < 0 {
			firstAfter = line
		}
		last = end + stop + 1
	}
	if last < 0 {
		return nil, false, fmt.Errorf("%s: no ee/ blank import to place %s beside", filename, name)
	}
	pos := last
	if firstAfter >= 0 {
		pos = firstAfter
	}
	eol := "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		eol = "\r\n"
	}
	var out bytes.Buffer
	out.Write(data[:pos])
	fmt.Fprintf(&out, "\t_ %q%s", current, eol)
	out.Write(data[pos:])
	return out.Bytes(), true, nil
}

type installedFile struct {
	name string
	data []byte
	info fs.FileInfo
}

// Restore files only while they are still the same files this invocation
// installed. Another editor may have replaced one while output was pending.
func (f installedFile) unchanged(root *os.Root) bool {
	info, err := root.Lstat(f.name)
	if err != nil || f.info == nil || !os.SameFile(f.info, info) || f.info.Mode() != info.Mode() {
		return false
	}
	data, err := root.ReadFile(f.name)
	return err == nil && bytes.Equal(data, f.data)
}

type change struct {
	installedFile
	stage, backup string
	original      []byte
}

func prepareImports(root *os.Root, name, staging string) ([]change, []string, error) {
	var changes []change
	var linked []string
	for i, file := range wiring {
		info, err := root.Lstat(file)
		if err != nil {
			return nil, nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("%s must be a regular file", file)
		}
		original, err := root.ReadFile(file)
		if err != nil {
			return nil, nil, err
		}
		updated, changed, err := importsWith(name, file, original)
		if err != nil {
			return nil, nil, err
		}
		if !changed {
			continue
		}
		step := change{installedFile: installedFile{name: file, data: updated}, stage: fmt.Sprintf("%s/new-%d", staging, i), backup: fmt.Sprintf("%s/before-%d", staging, i), original: original}
		if err := root.WriteFile(step.stage, updated, info.Mode().Perm()); err != nil {
			return nil, nil, err
		}
		if err := root.Chmod(step.stage, info.Mode().Perm()); err != nil {
			return nil, nil, err
		}
		if err := root.WriteFile(step.backup, original, 0600); err != nil {
			return nil, nil, err
		}
		if err := root.Chmod(step.backup, info.Mode().Perm()); err != nil {
			return nil, nil, err
		}
		step.info, err = root.Lstat(step.stage)
		if err != nil {
			return nil, nil, err
		}
		changes = append(changes, step)
		linked = append(linked, file)
	}
	return changes, linked, nil
}

type values struct{ Name, Flag, Route, Title, Module, Wired string }

func generate(root *os.Root, o options, out io.Writer) (err error) {
	info, err := root.Lstat("ee")
	if err == nil && !info.IsDir() {
		return errors.New("ee must be a local directory")
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := root.MkdirAll("ee", 0755); err != nil {
		return err
	}
	unlock, err := lockEE(root)
	if err != nil {
		return fmt.Errorf("cannot acquire the Enterprise module generator lock: %w", err)
	}
	defer func() { err = errors.Join(err, unlock()) }()
	staging := "ee/.new-ee-module-" + rand.Text()
	if err := root.Mkdir(staging, 0700); err != nil {
		return err
	}
	keepBackup := false
	defer func() {
		if !keepBackup {
			err = errors.Join(err, root.RemoveAll(staging))
		}
	}()
	pkg := "ee/" + o.name
	if _, err := root.Lstat(pkg); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("%s exists; change it in place", pkg)
	}
	changes, linked, err := prepareImports(root, o.name, staging)
	if err != nil {
		return err
	}
	title := strings.ToUpper(o.flag[:1]) + strings.ReplaceAll(o.flag[1:], "_", " ")
	v := values{Name: o.name, Flag: o.flag, Route: strings.ReplaceAll(o.flag, "_", "-"), Title: title, Module: module, Wired: strings.Join(linked, ", ")}
	if len(linked) == 0 {
		v.Wired = "nothing new"
	}
	// Claim the target without replacing an existing directory or symlink.
	if err := root.Mkdir(pkg, 0755); err != nil {
		return err
	}
	pkgInfo, err := root.Lstat(pkg)
	if err != nil {
		return err
	}
	var created []installedFile
	var installed []change
	defer func() {
		if err == nil {
			return
		}
		for _, step := range installed {
			if !step.unchanged(root) {
				keepBackup = true
				err = errors.Join(err, fmt.Errorf("kept concurrent edits to %s; original is in %s", step.name, step.backup))
				continue
			}
			if restore := root.Rename(step.backup, step.name); restore != nil {
				keepBackup = true
				err = errors.Join(err, fmt.Errorf("restore %s from %s: %w", step.name, step.backup, restore))
			}
		}
		for _, file := range created {
			if file.unchanged(root) {
				err = errors.Join(err, root.Remove(file.name))
			}
		}
		// Remove the directory only if it is still ours and now empty.
		info, statErr := root.Lstat(pkg)
		if statErr == nil && os.SameFile(info, pkgInfo) {
			err = errors.Join(err, root.Remove(pkg))
		}
	}()
	for _, item := range []struct{ tmpl, suffix string }{{"module.go.tmpl", ".go"}, {"module_test.go.tmpl", "_test.go"}} {
		var body bytes.Buffer
		if err := templates.ExecuteTemplate(&body, item.tmpl, v); err != nil {
			return err
		}
		dest := path.Join(pkg, o.name+item.suffix)
		file, err := root.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			return err
		}
		info, statErr := file.Stat()
		n, writeErr := file.Write(body.Bytes())
		created = append(created, installedFile{name: dest, info: info, data: body.Bytes()[:n]})
		if err := errors.Join(statErr, writeErr, file.Close()); err != nil {
			return err
		}
	}
	for _, step := range changes {
		current, err := root.ReadFile(step.name)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, step.original) {
			return fmt.Errorf("%s changed during scaffolding", step.name)
		}
		if err := root.Rename(step.stage, step.name); err != nil {
			return err
		}
		installed = append(installed, step)
	}
	if err := templates.ExecuteTemplate(out, "checklist.txt.tmpl", v); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out)
	return err
}

func run(args []string, out, errOut io.Writer) int {
	opts, err := parse(args, errOut)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(errOut, "new-ee-module:", err)
		return 2
	}
	root, err := os.OpenRoot(opts.root)
	if err == nil {
		defer root.Close()
		err = generate(root, opts, out)
	}
	if err != nil {
		fmt.Fprintln(errOut, "new-ee-module:", err)
		return 1
	}
	return 0
}
func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
