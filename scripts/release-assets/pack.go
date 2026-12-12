package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

type entry struct {
	name string
	size int64
	mode os.FileMode
	r    io.Reader
}

const compression = flate.DefaultCompression

func (t target) writeArchive(out io.Writer, files []entry, epoch int64) error {
	if t.system == "windows" {
		w := zip.NewWriter(out)
		w.RegisterCompressor(zip.Deflate, func(dest io.Writer) (io.WriteCloser, error) { return flate.NewWriter(dest, compression) })
		date := time.Unix(max(epoch, 315532800), 0).UTC()
		if date.Year() > 2107 {
			return errors.New("timestamp is outside the ZIP range")
		}
		for _, f := range files {
			hdr := &zip.FileHeader{Name: f.name, Method: zip.Deflate}
			hdr.SetMode(f.mode)
			dosDate := date.Day() | int(date.Month())<<5 | (date.Year()-1980)<<9
			dosTime := date.Second()/2 | date.Minute()<<5 | date.Hour()<<11
			if dosDate < 0 || dosDate > 65535 || dosTime < 0 || dosTime > 65535 {
				return errors.New("invalid DOS timestamp")
			}
			hdr.ModifiedDate = uint16(dosDate)
			hdr.ModifiedTime = uint16(dosTime)
			dest, err := w.CreateHeader(hdr)
			if err != nil {
				return err
			}
			if err = copyEntry(dest, f); err != nil {
				return err
			}
		}
		return w.Close()
	}
	gz, err := gzip.NewWriterLevel(out, compression)
	if err != nil {
		return err
	}
	w := tar.NewWriter(gz)
	for _, f := range files {
		h := &tar.Header{Name: f.name, Mode: int64(f.mode.Perm()), Size: f.size, Typeflag: tar.TypeReg, ModTime: time.Unix(epoch, 0).UTC(), Format: tar.FormatUSTAR}
		if err = w.WriteHeader(h); err != nil {
			return err
		}
		if err = copyEntry(w, f); err != nil {
			return err
		}
	}
	return errors.Join(w.Close(), gz.Close())
}
func copyEntry(w io.Writer, f entry) error {
	if f.size <= 0 || f.size > maxBinary {
		return fmt.Errorf("%s size out of bounds", f.name)
	}
	if _, err := io.CopyN(w, f.r, f.size); err != nil {
		return err
	}
	var next [1]byte
	n, err := f.r.Read(next[:])
	if n != 0 || err != io.EOF {
		return fmt.Errorf("%s changed while packing", f.name)
	}
	return nil
}
func (t target) pack(dest, bins *os.Root, v string, shared map[string][]byte, epoch int64) (string, error) {
	binary, size, err := regular(bins, path.Join(t.platform(), t.binary()), maxBinary)
	if err != nil {
		return "", fmt.Errorf("the %s/%s executable is missing or invalid: %w", t.system, t.arch, err)
	}
	defer binary.Close()
	top := t.top(v) + "/"
	files := []entry{{top + t.binary(), size, 0755, binary}}
	add := func(n string, data []byte) {
		files = append(files, entry{top + n, int64(len(data)), 0644, bytes.NewReader(data)})
	}
	add("README.txt", []byte(t.instructions(v)))
	for name, data := range shared {
		add(name, data)
	}
	slices.SortFunc(files, func(a, b entry) int { return strings.Compare(a.name, b.name) })
	file, err := dest.OpenFile(t.archive(v), os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	err = t.writeArchive(io.MultiWriter(file, hash), files, epoch)
	err = errors.Join(err, file.Close())
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func pack(root, binaries, edition, out, version string, epoch int64) (string, error) {
	if err := validVersion(version); err != nil {
		return "", err
	}
	if epoch < 0 {
		return "", errors.New("the epoch is the commit time, in seconds")
	}
	sources, err := os.OpenRoot(root)
	if err != nil {
		return "", err
	}
	defer sources.Close()
	flag, err := os.OpenRoot(edition)
	if err != nil {
		return "", err
	}
	defer flag.Close()
	bins, err := os.OpenRoot(binaries)
	if err != nil {
		return "", err
	}
	defer bins.Close()
	shared := map[string][]byte{}
	for _, group := range []struct {
		root *os.Root
		list []sourceFile
	}{{sources, notices}, {flag, editions}} {
		for _, f := range group.list {
			b, err := readSmall(group.root, f.source, maxDocument)
			if err != nil {
				return "", fmt.Errorf("%s is missing or invalid: %w", f.source, err)
			}
			shared[f.inside] = b
		}
	}
	api, err := readSmall(sources, "api/openapi.yaml", maxDocument)
	if err != nil {
		return "", err
	}
	parent, err := filepath.Abs(filepath.Dir(out))
	if err != nil {
		return "", err
	}
	name := filepath.Base(out)
	if !filepath.IsLocal(name) || name == "." {
		return "", errors.New("invalid output directory")
	}
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", err
	} // #nosec G703 -- the CLI specifies the destination; its children use os.Root.
	scope, err := os.OpenRoot(parent)
	if err != nil {
		return "", err
	}
	defer scope.Close()
	if err := emptyOutput(scope, name); err != nil {
		return "", err
	}
	stage := ".release-assets-" + rand.Text()
	if err := scope.Mkdir(stage, 0700); err != nil {
		return "", err
	}
	defer scope.RemoveAll(stage)
	dest, err := scope.OpenRoot(stage)
	if err != nil {
		return "", err
	}
	defer dest.Close()
	// Two simultaneous encoders bound memory and CPU on shared runners. Each
	// worker streams one executable, and hashes its compressed output once.
	type result struct {
		digest string
		err    error
	}
	results := make([]result, len(targets))
	work := make(chan int, len(targets))
	for i := range targets {
		work <- i
	}
	close(work)
	var pool sync.WaitGroup
	for range min(2, runtime.GOMAXPROCS(0)) {
		pool.Go(func() {
			for i := range work {
				results[i].digest, results[i].err = targets[i].pack(dest, bins, version, shared, epoch)
			}
		})
	}
	pool.Wait()
	sums := map[string]string{openAPI(version): checksum(api)}
	for i, r := range results {
		if r.err != nil {
			return "", r.err
		}
		sums[targets[i].archive(version)] = r.digest
	}
	if err := dest.WriteFile(openAPI(version), api, 0600); err != nil {
		return "", err
	}
	text := sumText(sums)
	if err := dest.WriteFile(sumsName, text, 0600); err != nil {
		return "", err
	}
	// A partially written release is never visible. A concurrent pack that
	// published first leaves a nonempty directory, which Rename cannot replace.
	if err := emptyOutput(scope, name); err != nil {
		return "", err
	}
	if st, err := scope.Stat(name); err == nil && st.IsDir() {
		if err := scope.Remove(name); err != nil {
			return "", err
		}
	}
	if err := scope.Rename(stage, name); err != nil {
		return "", err
	}
	return checksum(text), nil
}
func emptyOutput(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("output is not a directory")
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%s is not empty", name)
}
