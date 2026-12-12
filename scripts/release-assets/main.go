package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func run(args []string, out, diag io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected release-assets command")
	}
	cmd := args[0]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(diag)
	v := fs.String("version", "", "release version")
	if cmd == "pack" {
		root := fs.String("root", "", "source checkout")
		bins := fs.String("binaries", "", "built executable directory")
		edition := fs.String("edition", "", "edition files")
		dir := fs.String("out", "", "asset output")
		epoch := fs.Int64("epoch", -1, "commit time")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() > 0 || *bins == "" || *edition == "" || *dir == "" {
			return errors.New("pack requires --binaries, --edition, --out, --version and --epoch")
		}
		if *root == "" {
			data, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
			if err != nil {
				return err
			}
			*root = strings.TrimSuffix(string(data), "\n")
		}
		sum, err := pack(*root, *bins, *edition, *dir, *v, *epoch)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, sum)
		return err
	}
	switch cmd {
	case "signed", "openapi":
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		if err := validVersion(*v); err != nil {
			return err
		}
		value := openAPI(*v)
		if cmd == "signed" {
			value = strings.Join(signedNames(*v), "\n")
		}
		_, err := fmt.Fprintln(out, value)
		return err
	case "binary":
		archive := fs.String("archive", "", "archive path")
		want := fs.String("sums-sha256", "", "trusted checksum file digest for extraction")
		dest := fs.String("out", "", "executable output")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *archive == "" || *dest == "" {
			return errors.New("binary requires --archive and --out")
		}
		given := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "sums-sha256" {
				given = true
			}
		})
		if given {
			return extractVerified(*archive, *v, *dest, *want)
		}
		return extract(*archive, *v, *dest)
	case "verify", "finalize", "record", "version", "sums-digest":
		dir := fs.String("assets", "", "assets directory")
		var want, sbom, stated string
		var final bool
		if cmd == "verify" || cmd == "finalize" || cmd == "record" {
			fs.StringVar(&want, "sums-sha256", "", "trusted SHA256SUMS digest")
		}
		if cmd == "verify" {
			fs.BoolVar(&final, "final", false, "require final SBOM")
		}
		if cmd == "finalize" {
			fs.StringVar(&sbom, "sbom", "", "scan SBOM")
			fs.StringVar(&stated, "sbom-sha256", "", "scan digest")
		}
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *dir == "" {
			return errors.New("--assets is required")
		}
		bad := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "sums-sha256" && want == "" {
				bad = true
			}
		})
		if bad {
			return errors.New("SHA256SUMS differs from the digest the build job recorded")
		}
		path, err := filepath.Abs(*dir)
		if err != nil {
			return err
		}
		root, err := os.OpenRoot(path)
		if err != nil {
			return err
		}
		defer root.Close()
		switch cmd {
		case "verify":
			listed, digest, err := verify(root, *v, want, final, "")
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(diag, "%d files match SHA256SUMS (%s)\n", len(listed), digest)
			return err
		case "finalize":
			if want == "" || stated == "" || sbom == "" {
				return errors.New("finalize requires the build digest and the scan SBOM and digest")
			}
			digest, changed, err := finalize(root, *v, want, sbom, stated)
			if err != nil {
				return err
			}
			added := 0
			if changed {
				added = 1
			}
			if _, err = fmt.Fprintf(diag, "SBOM: %d added, 0 changed, 0 removed\n", added); err != nil {
				return err
			}
			_, err = fmt.Fprintln(out, digest)
			return err
		case "record":
			entries, err := record(root, *v, want)
			if err != nil {
				return err
			}
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(entries)
		case "version":
			version, err := inferVersion(root)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(out, version)
			return err
		default:
			_, sum, err := readSums(root)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(out, sum)
			return err
		}
	}
	return errors.New("unknown release-assets command")
}
func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "release-assets:", err)
		os.Exit(1)
	}
}
