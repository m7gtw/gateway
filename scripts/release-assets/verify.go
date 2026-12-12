package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var sumLine = regexp.MustCompile(`^([0-9a-f]{64})  ([A-Za-z0-9][A-Za-z0-9._-]*)$`)

const archiveLimit = maxBinary + maxDocument*12

func readSums(root *os.Root) (map[string]string, string, error) {
	info, err := root.Lstat(sumsName)
	if err != nil || !info.Mode().IsRegular() {
		return nil, "", errors.New("SHA256SUMS is missing or not ASCII")
	}
	raw, err := readSmall(root, sumsName, 1<<20)
	if err != nil {
		return nil, "", err
	}
	sums := map[string]string{}
	scan := bufio.NewScanner(bytes.NewReader(raw))
	for scan.Scan() {
		m := sumLine.FindStringSubmatch(scan.Text())
		if m == nil || sums[m[2]] != "" {
			return nil, "", errors.New("SHA256SUMS has a malformed or repeated line")
		}
		sums[m[2]] = m[1]
	}
	return sums, checksum(raw), scan.Err()
}
func (t target) members(v string) map[string]bool {
	base := t.top(v) + "/"
	names := map[string]bool{base + t.binary(): true, base + "README.txt": false}
	for _, set := range [][]sourceFile{notices, editions} {
		for _, f := range set {
			names[base+f.inside] = false
		}
	}
	return names
}
func (t target) inspect(root *os.Root, v string, binary io.Writer) error {
	name := t.archive(v)
	f, size, err := regular(root, name, archiveLimit)
	if err != nil {
		return err
	}
	defer f.Close()
	expected := t.members(v)
	seen := map[string]bool{}
	consume := func(n string, mode os.FileMode, length int64, reader io.Reader) error {
		exe, ok := expected[n]
		if !mode.IsRegular() || seen[n] {
			return fmt.Errorf("%s: %s is not a plain file", name, n)
		}
		if !ok || (mode.Perm()&0111 != 0) != exe {
			return fmt.Errorf("%s does not hold exactly its members", name)
		}
		if length <= 0 || length > maxBinary || !exe && length > maxDocument {
			return fmt.Errorf("%s: member size is out of bounds", name)
		}
		seen[n] = true
		dest := io.Discard
		if exe && binary != nil {
			dest = binary
		}
		nread, err := io.Copy(dest, io.LimitReader(reader, length+1))
		if err != nil {
			return err
		}
		if nread != length {
			return fmt.Errorf("unexpected member length for %s", n)
		}
		return nil
	}
	if t.system == "windows" {
		if err := checkZIPDirectory(f, size, len(expected)); err != nil {
			return fmt.Errorf("%s is not a readable archive: %w", name, err)
		}
		z, err := zip.NewReader(f, size)
		if err != nil {
			return fmt.Errorf("%s is not a readable archive: %w", name, err)
		}
		if len(z.File) != len(expected) {
			return fmt.Errorf("%s does not hold exactly its members", name)
		}
		for _, file := range z.File {
			if file.UncompressedSize64 > uint64(maxBinary) {
				return fmt.Errorf("%s: member size is out of bounds", name)
			}
			r, err := file.Open()
			if err != nil {
				return err
			}
			err = errors.Join(consume(file.Name, file.Mode(), int64(file.UncompressedSize64), r), r.Close())
			if err != nil {
				return err
			}
		}
	} else {
		z, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("%s is not a readable archive: %w", name, err)
		}
		defer z.Close()
		tr := tar.NewReader(z)
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return fmt.Errorf("%s is not a readable archive: %w", name, err)
			}
			if hdr.Typeflag != tar.TypeReg {
				return fmt.Errorf("%s: %s is not a plain file", name, hdr.Name)
			}
			if err := consume(hdr.Name, hdr.FileInfo().Mode(), hdr.Size, tr); err != nil {
				return err
			}
		}
		// Consume normal tar record padding and verify the gzip checksum at EOF.
		tail, err := io.ReadAll(io.LimitReader(z, 10241))
		if err != nil || len(tail) > 10240 || len(bytes.Trim(tail, "\x00")) != 0 {
			return fmt.Errorf("%s has invalid gzip padding or checksum", name)
		}
	}
	if len(seen) != len(expected) {
		return fmt.Errorf("%s does not hold exactly its members", name)
	}
	return nil
}
func extract(archive, v, out string) error {
	if err := validVersion(v); err != nil {
		return err
	}
	var t target
	for _, item := range targets {
		if filepath.Base(archive) == item.archive(v) {
			t = item
			break
		}
	}
	if t.system == "" {
		return fmt.Errorf("%s is not an archive of %s", filepath.Base(archive), v)
	}
	source, err := os.OpenRoot(filepath.Dir(archive))
	if err != nil {
		return err
	}
	defer source.Close()
	dest, err := os.OpenRoot(filepath.Dir(out))
	if err != nil {
		return err
	}
	defer dest.Close()
	// Validate the complete archive before exposing the executable; Link is
	// atomic and cannot overwrite an existing destination.
	stage := ".release-binary-" + rand.Text()
	f, err := dest.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	defer dest.Remove(stage)
	if err := errors.Join(t.inspect(source, v, f), f.Close()); err != nil {
		return err
	}
	return dest.Link(stage, filepath.Base(out))
}
func verify(root *os.Root, v, want string, final bool, orphan string) (map[string]string, string, error) {
	if err := validVersion(v); err != nil {
		return nil, "", err
	}
	listed, digest, err := readSums(root)
	if err != nil {
		return nil, "", err
	}
	if want != "" && want != digest {
		return nil, "", errors.New("SHA256SUMS differs from the digest the build job recorded")
	}
	expected := builtNames(v)
	if _, ok := listed[sbomName(v)]; ok {
		expected = append(expected, sbomName(v))
	} else if final {
		return nil, "", errors.New("SHA256SUMS does not list the SBOM")
	}
	slices.Sort(expected)
	if !slices.Equal(expected, sortedKeys(listed)) {
		return nil, "", fmt.Errorf("SHA256SUMS does not list exactly the files of %s", v)
	}
	allowed := map[string]bool{sumsName: true}
	for _, name := range expected {
		allowed[name] = true
	}
	for _, name := range signedNames(v) {
		allowed[name+".sigstore.json"] = true
	}
	if orphan != "" {
		allowed[orphan] = true
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, "", err
	}
	present := map[string]bool{}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			return nil, "", errors.New("the assets directory holds something that is not a plain file")
		}
		if !allowed[e.Name()] {
			return nil, "", fmt.Errorf("the assets directory does not hold exactly the listed files: %s", e.Name())
		}
		present[e.Name()] = true
	}
	for _, name := range expected {
		if !present[name] {
			return nil, "", fmt.Errorf("the assets directory does not hold exactly the listed files: %s", name)
		}
		f, _, err := regular(root, name, archiveLimit)
		if err != nil {
			return nil, "", err
		}
		sum, err := fileHash(f)
		f.Close()
		if err != nil {
			return nil, "", err
		}
		if sum != listed[name] {
			return nil, "", fmt.Errorf("%s differs from its line in SHA256SUMS", name)
		}
	}
	for _, t := range targets {
		if err := t.inspect(root, v, nil); err != nil {
			return nil, "", err
		}
	}
	return listed, digest, nil
}
func inferVersion(root *os.Root) (string, error) {
	listed, _, err := readSums(root)
	if err != nil {
		return "", err
	}
	v := ""
	for name := range listed {
		if strings.HasPrefix(name, product+"-") && strings.HasSuffix(name, "-openapi.yaml") {
			candidate := strings.TrimSuffix(strings.TrimPrefix(name, product+"-"), "-openapi.yaml")
			if validVersion(candidate) != nil || v != "" {
				return "", errors.New("the release assets name no single version")
			}
			v = candidate
		}
	}
	if v == "" {
		return "", errors.New("the release assets name no single version")
	}
	return v, nil
}

// ZIP directories from the release pipeline list nine short fixed paths. Read
// their terminal record before archive/zip allocates for a claimed directory.
func checkZIPDirectory(r io.ReaderAt, size int64, count int) error {
	var end [22]byte
	if size < int64(len(end)) {
		return errors.New("short ZIP")
	}
	if _, err := r.ReadAt(end[:], size-int64(len(end))); err != nil {
		return err
	}
	u16 := binary.LittleEndian.Uint16
	u32 := binary.LittleEndian.Uint32
	if string(end[:4]) != "PK\x05\x06" || u16(end[4:6]) != 0 || u16(end[6:8]) != 0 || int(u16(end[8:10])) != count || int(u16(end[10:12])) != count || u16(end[20:22]) != 0 {
		return errors.New("unexpected ZIP directory")
	}
	length := int64(u32(end[12:16]))
	offset := int64(u32(end[16:20]))
	if length > 1<<16 || offset+length != size-int64(len(end)) {
		return errors.New("invalid ZIP directory size")
	}
	return nil
}

// A scan extracts from a private snapshot whose compressed bytes match the
// build's checksum file. Replacing an input after its initial verification
// cannot substitute different executable bytes.
func extractVerified(archive, v, out, sums string) error {
	if err := validVersion(v); err != nil {
		return err
	}
	if len(sums) != 64 {
		return errors.New("invalid SHA256SUMS digest")
	}
	root, err := os.OpenRoot(filepath.Dir(archive))
	if err != nil {
		return err
	}
	defer root.Close()
	listed, digest, err := readSums(root)
	if err != nil || digest != sums {
		return errors.New("SHA256SUMS differs from the digest the build job recorded")
	}
	name := filepath.Base(archive)
	want, ok := listed[name]
	if !ok {
		return errors.New("archive not in checksum list")
	}
	f, size, err := regular(root, name, archiveLimit)
	if err != nil {
		return err
	}
	defer f.Close()
	tmp, err := os.MkdirTemp("", "release-extract-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	private, err := os.OpenRoot(tmp)
	if err != nil {
		return err
	}
	defer private.Close()
	dest, err := private.OpenFile(name, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dest, h), io.LimitReader(f, size+1))
	err = errors.Join(err, dest.Close())
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != want {
		return errors.New("archive differs from the build checksum")
	}
	return extract(filepath.Join(tmp, name), v, out)
}
