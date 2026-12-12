// Command release-image prepares and verifies the immutable inputs of a release.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var tagPattern = regexp.MustCompile(`^v((0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.[1-9][0-9]*)?)$`)

func version(tag string) (string, error) {
	if strings.Contains(tag, "+") {
		return "", errors.New("build metadata (+...) is not part of a release tag")
	}
	m := tagPattern.FindStringSubmatch(tag)
	if m == nil {
		return "", errors.New("expected v<major>.<minor>.<patch> or v<major>.<minor>.<patch>-rc.<n>")
	}
	return m[1], nil
}
func nextVersion(root string) (string, error) {
	if root == "" {
		out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
		if err != nil {
			return "", fmt.Errorf("locate current checkout: %w", err)
		}
		root = strings.TrimSuffix(string(out), "\n")
	}
	scope, err := os.OpenRoot(root)
	if err != nil {
		return "", err
	}
	defer scope.Close()
	f, err := regularAt(scope, filepath.Join("release", "next-version"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	data, err := bounded(f, st.Size())
	if err != nil {
		return "", err
	}
	text := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(data))
	if !strings.HasSuffix(text, "\n") || strings.Count(text, "\n") != 1 {
		return "", errors.New("release/next-version must contain one line")
	}
	return version("v" + strings.TrimSuffix(text, "\n"))
}
func run(args []string, root string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected version, line, next, split, verify or private")
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	switch cmd {
	case "version", "line":
		tag := fs.String("tag", "", "release tag")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		v, err := version(*tag)
		if err != nil {
			return err
		}
		if cmd == "line" {
			parts := strings.Split(v, ".")
			v = "release/" + parts[0] + "." + parts[1]
		}
		_, err = fmt.Fprintln(out, v)
		return err
	case "signing-inputs":
		if len(args) != 5 {
			return errors.New("expected image, SBOM and private directories, and both SBOM digests")
		}
		return signingInputs(args[0], args[1], args[2], args[3:], out)
	case "next":
		if len(args) != 0 {
			return errors.New("next takes no arguments")
		}
		v, err := nextVersion(root)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, v)
		return err
	case "private":
		reg := fs.String("registry", "", "registry host")
		repo := fs.String("repository", "", "repository")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New("unexpected privacy arguments")
		}
		status, err := private(*reg, *repo, anonymousClient())
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s/%s: anonymous access refused (%d)\n", *reg, *repo, status)
		return err
	case "split", "verify":
		var record string
		var require bool
		if cmd == "verify" {
			var positional []string
			for i := 0; i < len(args); i++ {
				switch {
				case args[i] == "--record" && i+1 < len(args):
					i++
					record = args[i]
				case strings.HasPrefix(args[i], "--record="):
					record = strings.TrimPrefix(args[i], "--record=")
				case args[i] == "--require-archive-digest":
					require = true
				case strings.HasPrefix(args[i], "-"):
					return errors.New("unknown verification option")
				default:
					positional = append(positional, args[i])
				}
			}
			args = positional
		}
		if len(args) != 2 {
			return errors.New("expected two arguments")
		}
		tmp, err := os.MkdirTemp("", "release-image-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		l, err := readLayout(args[0], tmp)
		if err != nil {
			return err
		}
		defer l.file.Close()
		if cmd == "verify" {
			if err := l.verify(args[1], record, require); err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "%s: intact, %s\n", args[1], strings.Join(platforms, ", "))
			return err
		}
		data, err := l.split(args[1])
		if err != nil {
			return err
		}
		_, err = out.Write(data)
		return err
	default:
		return errors.New("unknown release-image command")
	}
}
func main() {
	if err := run(os.Args[1:], "", os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "release-image:", err)
		os.Exit(1)
	}
}
