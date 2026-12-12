package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const sample = "1.2.3"
const epoch int64 = 1765000000

type fixture struct {
	dir, root, bins, out, sbom string
	sums                       string
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func put(t *testing.T, name string, data []byte) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(name), 0700))
	must(t, os.WriteFile(name, data, 0600))
}
func get(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	must(t, err)
	return b
}
func setup(t *testing.T) fixture {
	t.Helper()
	dir := t.TempDir()
	f := fixture{dir: dir, root: filepath.Join(dir, "root"), bins: filepath.Join(dir, "built"), out: filepath.Join(dir, "assets"), sbom: filepath.Join(dir, "sbom")}
	for _, name := range []string{"LICENSE", "ee/LICENSE", "internal/gateway/third_party/codex/LICENSE", "internal/gateway/third_party/codex/NOTICE", "internal/gateway/third_party/codex/SOURCE.json", "config/gateway.yaml", "config/edition-defaults.json", "api/openapi.yaml"} {
		put(t, filepath.Join(f.root, name), []byte(name+"\n"))
	}
	for _, target := range targets {
		put(t, filepath.Join(f.bins, target.platform(), target.binary()), []byte("exe "+target.platform()))
	}
	put(t, f.sbom, []byte(`{"bomFormat":"CycloneDX","components":[{"purl":"pkg:golang/example.invalid/m@v1.0.0"}]}`))
	var err error
	f.sums, err = pack(f.root, f.bins, f.root, f.out, sample, epoch)
	must(t, err)
	return f
}
func (f fixture) scope(t *testing.T) *os.Root {
	r, err := os.OpenRoot(f.out)
	must(t, err)
	t.Cleanup(func() { r.Close() })
	return r
}
func hasErr(t *testing.T, err error, part string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), part) {
		t.Fatalf("want error %q, got %v", part, err)
	}
}
func TestPackRelease(t *testing.T) {
	f := setup(t)
	r := f.scope(t)
	listed, digest, err := verify(r, sample, f.sums, false, "")
	must(t, err)
	if len(listed) != 7 || digest != checksum(get(t, filepath.Join(f.out, sumsName))) {
		t.Fatal("invalid release inventory")
	}
	for _, name := range builtNames(sample) {
		if checksum(get(t, filepath.Join(f.out, name))) != listed[name] {
			t.Fatal(name)
		}
	}
	if string(get(t, filepath.Join(f.out, openAPI(sample)))) != "api/openapi.yaml\n" {
		t.Fatal("OpenAPI changed")
	}
	for _, target := range targets {
		file := filepath.Join(f.out, target.archive(sample))
		out := filepath.Join(f.dir, "copy-"+target.platform())
		must(t, extract(file, sample, out))
		if string(get(t, out)) != "exe "+target.platform() {
			t.Fatal("changed executable")
		}
		if err := extract(file, sample, out); err == nil {
			t.Fatal("overwrote an executable")
		}
		top := target.top(sample) + "/"
		if target.system == "windows" {
			z, err := zip.OpenReader(file)
			must(t, err)
			for _, e := range z.File {
				if e.Name == top+"README.txt" {
					r, err := e.Open()
					must(t, err)
					b, err := io.ReadAll(r)
					must(t, err)
					r.Close()
					if !bytes.Contains(b, []byte("\r\n")) {
						t.Fatal("Windows README has no CRLF")
					}
				}
			}
			z.Close()
		} else {
			a, err := os.Open(file)
			must(t, err)
			gz, err := gzip.NewReader(a)
			must(t, err)
			tr := tar.NewReader(gz)
			var order []string
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				must(t, err)
				order = append(order, h.Name)
				if h.ModTime.Unix() != epoch || h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" || h.Mode != 0644 && h.Mode != 0755 {
					t.Fatal(h)
				}
				if h.Name == top+"README.txt" {
					b, err := io.ReadAll(tr)
					must(t, err)
					if !bytes.Contains(b, []byte("m7gtw "+sample+" for "+target.system+"/"+target.arch)) || bytes.Contains(b, []byte("\r\n")) {
						t.Fatal("README")
					}
				}
			}
			if !slices.IsSorted(order) || len(order) != 9 {
				t.Fatal(order)
			}
			gz.Close()
			a.Close()
		}
	}
	again, err := pack(f.root, f.bins, f.root, filepath.Join(f.dir, "again"), sample, epoch)
	must(t, err)
	later, err := pack(f.root, f.bins, f.root, filepath.Join(f.dir, "later"), sample, epoch+2)
	must(t, err)
	if again != digest || later == digest {
		t.Fatal("non-reproducible archive or missing epoch")
	}
}
func TestInvalidPackDoesNotLeaveOutputs(t *testing.T) {
	f := setup(t)
	out := filepath.Join(f.dir, "failed")
	for _, v := range []string{"1.2", "v1.2.3", "01.2.3", "1.2.3-rc.0", "1.2.3+meta"} {
		_, err := pack(f.root, f.bins, f.root, out, v, epoch)
		hasErr(t, err, "not a release version")
	}
	_, err := pack(f.root, f.bins, f.root, out, sample, -1)
	hasErr(t, err, "epoch")
	b := filepath.Join(f.bins, "windows-arm64", "gateway.exe")
	must(t, os.Remove(b))
	_, err = pack(f.root, f.bins, f.root, out, sample, epoch)
	hasErr(t, err, "windows/arm64 executable")
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("partial directory")
	}
	put(t, b, nil)
	_, err = pack(f.root, f.bins, f.root, out, sample, epoch)
	hasErr(t, err, "size limit")
	put(t, b, []byte("exe"))
	license := filepath.Join(f.root, "ee", "LICENSE")
	must(t, os.Remove(license))
	_, err = pack(f.root, f.bins, f.root, out, sample, epoch)
	hasErr(t, err, "ee/LICENSE is missing")
	put(t, license, []byte("notice"))
	_, err = pack(f.root, f.bins, f.root, f.out, sample, epoch)
	hasErr(t, err, "not empty")
	_, err = pack(f.root, f.bins, f.root, out, sample, epoch)
	must(t, err)
}
func TestChecksumAndFileSetFailures(t *testing.T) {
	for _, change := range []string{"wrong digest", "missing file", "modified", "extra", "signature link", "extra listing", "bad name", "duplicate", "uppercase checksum", "escape", "non ASCII", "missing checksum"} {
		t.Run(change, func(t *testing.T) {
			f := setup(t)
			root := f.scope(t)
			want := ""
			sums := filepath.Join(f.out, sumsName)
			name := openAPI(sample)
			path := filepath.Join(f.out, name)
			data := get(t, sums)
			expect := ""
			switch change {
			case "wrong digest":
				want = "bad"
				expect = "digest the build job recorded"
			case "missing file":
				must(t, os.Remove(path))
				expect = "exactly the listed files"
			case "modified":
				put(t, path, []byte("changed"))
				expect = "differs from its line"
			case "extra":
				put(t, filepath.Join(f.out, "unlisted"), []byte("unexpected"))
				expect = "exactly the listed files"
			case "signature link":
				must(t, os.Symlink(path, filepath.Join(f.out, sumsName+".sigstore.json")))
				expect = "plain file"
			case "extra listing":
				put(t, sums, append(data, []byte(strings.Repeat("0", 64)+"  extra\n")...))
				expect = "exactly the files"
			case "bad name", "escape", "uppercase checksum", "non ASCII", "duplicate":
				line := strings.Repeat("0", 64) + "  ../name"
				switch change {
				case "bad name":
					line = "0  nope"
				case "uppercase checksum":
					line = strings.Repeat("A", 64) + "  extra"
				case "non ASCII":
					line = string([]byte{0xff})
				case "duplicate":
					line = strings.Split(string(data), "\n")[0]
				}
				put(t, sums, append(data, []byte(line+"\n")...))
				expect = "malformed or repeated"
			case "missing checksum":
				must(t, os.Remove(sums))
				expect = "SHA256SUMS is missing"
			}
			_, _, err := verify(root, sample, want, false, "")
			hasErr(t, err, expect)
		})
	}
}
func TestRejectChangedArchiveLayoutWithValidDigests(t *testing.T) {
	for _, change := range []string{"extra", "missing", "link", "duplicate", "mode", "empty", "garbage"} {
		t.Run(change, func(t *testing.T) {
			f := setup(t)
			scope := f.scope(t)
			target := targets[0]
			archive := target.archive(sample)
			name := filepath.Join(f.out, archive)
			z, err := gzip.NewReader(bytes.NewReader(get(t, name)))
			must(t, err)
			tr := tar.NewReader(z)
			var result bytes.Buffer
			gz := gzip.NewWriter(&result)
			tw := tar.NewWriter(gz)
			write := func(h *tar.Header, b []byte) { must(t, tw.WriteHeader(h)); _, err := tw.Write(b); must(t, err) }
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				must(t, err)
				b, err := io.ReadAll(tr)
				must(t, err)
				if h.Name == target.top(sample)+"/gateway" {
					switch change {
					case "missing":
						continue
					case "link":
						h.Typeflag = tar.TypeSymlink
						h.Linkname = "elsewhere"
						h.Size = 0
						b = nil
					case "duplicate":
						write(h, b)
					case "mode":
						h.Mode = 0644
					case "empty":
						h.Size = 0
						b = nil
					}
				}
				write(h, b)
			}
			if change == "extra" {
				write(&tar.Header{Name: "unexpected", Typeflag: tar.TypeReg, Size: 1}, []byte("x"))
			}
			must(t, tw.Close())
			must(t, gz.Close())
			z.Close()
			payload := result.Bytes()
			if change == "garbage" {
				payload = []byte("invalid")
			}
			put(t, name, payload)
			sums, _, err := readSums(scope)
			must(t, err)
			sums[archive] = checksum(payload)
			put(t, filepath.Join(f.out, sumsName), sumText(sums))
			if _, _, err := verify(scope, sample, "", false, ""); err == nil {
				t.Fatal("accepted", change)
			}
			out := filepath.Join(f.dir, "extracted")
			if err := extract(name, sample, out); err == nil {
				t.Fatal("extracted", change)
			}
			if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("partial executable")
			}
		})
	}
}
func TestFinalizeAndRecord(t *testing.T) {
	f := setup(t)
	r := f.scope(t)
	data := get(t, f.sbom)
	stated := checksum(data)
	_, err := record(r, sample, "")
	hasErr(t, err, "does not list the SBOM")
	for _, bad := range [][]byte{[]byte("{}"), []byte(`{"bomFormat":"CycloneDX","components":[]}`), []byte(`{"bomFormat":"SPDX","components":[{}]}`), []byte(`{"bomformat":"CycloneDX","components":[{}]}`)} {
		put(t, f.sbom, bad)
		_, _, err := finalize(r, sample, f.sums, f.sbom, checksum(bad))
		hasErr(t, err, "CycloneDX")
	}
	put(t, f.sbom, data)
	_, _, err = finalize(r, sample, f.sums, f.sbom, strings.Repeat("0", 64))
	hasErr(t, err, "digest the scan job stated")
	final, added, err := finalize(r, sample, f.sums, f.sbom, stated)
	must(t, err)
	if !added || final == f.sums {
		t.Fatal("final digest")
	}
	for _, want := range []string{final, f.sums} {
		again, changed, err := finalize(r, sample, want, f.sbom, stated)
		must(t, err)
		if changed || final != again {
			t.Fatal("finalization not idempotent")
		}
	}
	_, _, err = finalize(r, sample, final, f.sbom, strings.Repeat("0", 64))
	hasErr(t, err, "digest the scan job stated")
	other := append(bytes.Clone(data), ' ')
	put(t, f.sbom, other)
	_, _, err = finalize(r, sample, f.sums, f.sbom, checksum(other))
	hasErr(t, err, "another SBOM")
	rows, err := record(r, sample, "")
	must(t, err)
	if len(rows) != 9 {
		t.Fatal(rows)
	}
	for _, e := range rows {
		b := get(t, filepath.Join(f.out, e.Name))
		if int64(len(b)) != e.Size || checksum(b) != e.SHA {
			t.Fatal(e)
		}
	}
	signed := signedNames(sample)
	if len(signed) != 7 || !slices.Contains(signed, sumsName) || slices.Contains(signed, openAPI(sample)) {
		t.Fatal(signed)
	}
	put(t, filepath.Join(f.out, signed[0]+".sigstore.json"), []byte("{}"))
	_, err = record(r, sample, "")
	hasErr(t, err, "signatures are incomplete")
	for _, name := range signed {
		put(t, filepath.Join(f.out, name+".sigstore.json"), []byte("{}"))
	}
	rows, err = record(r, sample, "")
	must(t, err)
	if len(rows) != 16 {
		t.Fatal(rows)
	}
	put(t, filepath.Join(f.out, openAPI(sample)+".sigstore.json"), []byte("{}"))
	_, err = record(r, sample, "")
	hasErr(t, err, "exactly the listed files")
}
func TestDigestBeforeArchiveAndOrphanRecovery(t *testing.T) {
	f := setup(t)
	r := f.scope(t)
	data := get(t, f.sbom)
	put(t, filepath.Join(f.out, sbomName(sample)), []byte("unrelated"))
	_, _, err := finalize(r, sample, f.sums, f.sbom, checksum(data))
	hasErr(t, err, "another SBOM")
	put(t, filepath.Join(f.out, sbomName(sample)), data)
	final, _, err := finalize(r, sample, f.sums, f.sbom, checksum(data))
	must(t, err)
	put(t, filepath.Join(f.out, targets[0].archive(sample)), []byte("corrupt"))
	_, _, err = finalize(r, sample, strings.Repeat("0", 64), f.sbom, checksum(data))
	hasErr(t, err, "digest the build job recorded")
	_, _, err = finalize(r, sample, final, f.sbom, checksum(data))
	hasErr(t, err, "differs from its line")
}
func TestCLIAndReplayInputs(t *testing.T) {
	f := setup(t)
	call := func(args ...string) (string, string, error) {
		var out, diag bytes.Buffer
		err := run(args, &out, &diag)
		return out.String(), diag.String(), err
	}
	v, _, err := call("version", "--assets", f.out)
	must(t, err)
	if v != sample+"\n" {
		t.Fatal(v)
	}
	sum, _, err := call("sums-digest", "--assets", f.out)
	must(t, err)
	if sum != f.sums+"\n" {
		t.Fatal(sum)
	}
	_, diag, err := call("verify", "--assets", f.out, "--version", sample, "--sums-sha256", f.sums)
	must(t, err)
	if !strings.Contains(diag, "7 files match") {
		t.Fatal(diag)
	}
	_, _, err = call("verify", "--assets", f.out, "--version", sample, "--sums-sha256", "")
	hasErr(t, err, "differs from the digest")
	_, _, err = call("verify", "--assets", f.out, "--version", sample, "--final")
	hasErr(t, err, "does not list the SBOM")
	cmd := []string{"finalize", "--assets", f.out, "--version", sample, "--sums-sha256", f.sums, "--sbom", f.sbom, "--sbom-sha256", checksum(get(t, f.sbom))}
	final, diag, err := call(cmd...)
	must(t, err)
	if len(strings.TrimSpace(final)) != 64 || !strings.Contains(diag, "1 added, 0 changed, 0 removed") {
		t.Fatal(final, diag)
	}
	again, diag, err := call(cmd...)
	must(t, err)
	if again != final || !strings.Contains(diag, "0 added, 0 changed, 0 removed") {
		t.Fatal(again, diag)
	}
	for _, refused := range []string{"", f.sums, strings.Repeat("0", 64)} {
		_, _, err := call("record", "--assets", f.out, "--version", sample, "--sums-sha256", refused)
		hasErr(t, err, "differs from the digest")
	}
	text, _, err := call("record", "--assets", f.out, "--version", sample, "--sums-sha256", strings.TrimSpace(final))
	must(t, err)
	var rows []evidence
	must(t, json.Unmarshal([]byte(text), &rows))
	if len(rows) != 9 {
		t.Fatal(rows)
	}
	for cmd, want := range map[string]string{"signed": strings.Join(signedNames(sample), "\n"), "openapi": openAPI(sample)} {
		s, _, err := call(cmd, "--version", sample)
		must(t, err)
		if s != want+"\n" {
			t.Fatal(s)
		}
	}
	_, _, err = call("signed", "--version", "1.2.3;x")
	hasErr(t, err, "not a release version")
}
func TestExtractionUsesApprovedCompressedBytes(t *testing.T) {
	f := setup(t)
	name := targets[0].archive(sample)
	archive := filepath.Join(f.out, name)
	out := filepath.Join(f.dir, "copy")
	must(t, extractVerified(archive, sample, out, f.sums))
	other := filepath.Join(f.dir, "copy2")
	_, err := os.Stat(other)
	if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	put(t, archive, []byte("replacement"))
	err = extractVerified(archive, sample, other, f.sums)
	hasErr(t, err, "archive differs from the build checksum")
	if _, err = os.Stat(other); !os.IsNotExist(err) {
		t.Fatal("partial output")
	}
}
