// Read the OCI layout as verified byte ranges. Layers remain on disk and
// the untouched bytes of each blob are used when writing platform archives.
package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const indexType = "application/vnd.oci.image.index.v1+json"
const manifestType = "application/vnd.oci.image.manifest.v1+json"
const blobLimit int64 = 1 << 30
const layoutLimit int64 = 12 << 30
const jsonLimit int64 = 8 << 20

var platforms = []string{"linux/amd64", "linux/arm64"}

type blobRange struct{ offset, size int64 }
type layout struct {
	file        *os.File
	blobs       map[string]blobRange
	files       map[string][]byte
	archiveHash string
}
type descriptor struct {
	MediaType string          `json:"mediaType"`
	Digest    string          `json:"digest"`
	Size      *int64          `json:"size"`
	Platform  json.RawMessage `json:"platform,omitempty"`
}
type indexDoc struct {
	Manifests []descriptor `json:"manifests"`
}
type platformImage struct {
	descriptor descriptor
	config     descriptor
	layers     []descriptor
}

func digestOf(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }
func isDigest(s string) bool {
	h, ok := strings.CutPrefix(s, "sha256:")
	if !ok || len(h) != 64 || strings.ToLower(h) != h {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil
}
func bounded(r io.Reader, size int64) ([]byte, error) {
	if size < 0 || size > jsonLimit {
		return nil, errors.New("invalid layout metadata size")
	}
	b, err := io.ReadAll(io.LimitReader(r, size+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) != size {
		return nil, errors.New("truncated layout metadata")
	}
	return b, nil
}
func boundedFile(name string) ([]byte, error) {
	f, err := openRegular(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return bounded(f, st.Size())
}
func openRegular(name string) (*os.File, error) {
	// The archive and optional record are explicit CLI paths. Resolve their
	// own symlinks once, then operate on that fixed name in its parent.
	resolved, err := filepath.EvalSymlinks(name)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return regularAt(root, filepath.Base(resolved))
}
func regularAt(root *os.Root, name string) (*os.File, error) {
	st, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	f, err := root.OpenFile(name, os.O_RDONLY|regularReadFlags, 0)
	if err != nil {
		return nil, err
	}
	got, err := f.Stat()
	if err != nil || !got.Mode().IsRegular() || !os.SameFile(st, got) {
		f.Close()
		return nil, errors.New("input file changed")
	}
	return f, nil
}

// buildx emits a plain tar. A compressed input is expanded once to private
// scratch, with a fixed bound, so all subsequent blob reads are seekable.
func readLayout(name, scratch string) (*layout, error) {
	f, err := openRegular(name)
	if err != nil {
		return nil, err
	}
	return readLayoutFile(f, scratch)
}
func readLayoutFile(f *os.File, scratch string) (*layout, error) {
	var success bool
	defer func() {
		if !success {
			f.Close()
		}
	}()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() > layoutLimit {
		return nil, errors.New("archive exceeds total size limit")
	}
	var sig [6]byte
	n, err := f.ReadAt(sig[:], 0)
	if err != nil && err != io.EOF {
		return nil, err
	}
	digest := sha256.New()
	input := io.TeeReader(f, digest)
	var decoded io.Reader
	var external string
	switch {
	case bytes.HasPrefix(sig[:n], []byte{0x1f, 0x8b}):
		z, err := gzip.NewReader(input)
		if err != nil {
			return nil, err
		}
		defer z.Close()
		decoded = z
	case bytes.HasPrefix(sig[:n], []byte("BZh")):
		decoded = bzip2.NewReader(input)
	case bytes.HasPrefix(sig[:n], []byte{0xfd, '7', 'z', 'X', 'Z', 0}):
		external = "xz"
	case bytes.HasPrefix(sig[:n], []byte{0x28, 0xb5, 0x2f, 0xfd}):
		external = "zstd"
	}
	var filter *exec.Cmd
	if external != "" {
		if external == "xz" {
			filter = exec.Command("xz", "-dc")
		} else {
			filter = exec.Command("zstd", "-dcq")
		}
		filter.Stdin = input
		stdout, err := filter.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err = filter.Start(); err != nil {
			return nil, err
		}
		decoded = stdout
	}
	if decoded != nil {
		unpacked, err := os.CreateTemp(scratch, "layout-")
		if err != nil {
			if filter != nil {
				filter.Process.Kill()
				filter.Wait()
			}
			return nil, err
		}
		length, copyErr := io.Copy(unpacked, io.LimitReader(decoded, layoutLimit+1))
		if filter != nil {
			if copyErr != nil || length > layoutLimit {
				filter.Process.Kill()
			}
			copyErr = errors.Join(copyErr, filter.Wait())
		}
		if copyErr != nil || length > layoutLimit {
			unpacked.Close()
			return nil, errors.New("invalid compressed layout or size limit exceeded")
		}
		if _, err = io.Copy(io.Discard, input); err != nil {
			unpacked.Close()
			return nil, err
		}
		f.Close()
		f = unpacked
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		input = f
	}
	l := &layout{file: f, blobs: map[string]blobRange{}, files: map[string][]byte{}}
	reader := tar.NewReader(input)
	seen := map[string]bool{}
	for {
		h, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		key := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag == tar.TypeDir {
			key = strings.TrimSuffix(key, "/")
			if key == "" || key == "." {
				continue
			}
		}
		if key == "" || key == "." || path.Clean(key) != key || !safePath(key) || seen[key] || len(seen) >= 16384 {
			return nil, fmt.Errorf("unsafe or repeated archive member %q", h.Name)
		}
		seen[key] = true
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size < 0 || h.Size > blobLimit {
			return nil, fmt.Errorf("unexpected archive member %q", h.Name)
		}
		if strings.HasPrefix(key, "blobs/") {
			suffix, ok := strings.CutPrefix(key, "blobs/sha256/")
			d := "sha256:" + suffix
			if !ok || !isDigest(d) {
				return nil, fmt.Errorf("invalid blob name %s", key)
			}
			pos, err := f.Seek(0, io.SeekCurrent)
			if err != nil {
				return nil, err
			}
			hash := sha256.New()
			if _, err := io.CopyN(hash, reader, h.Size); err != nil {
				return nil, err
			}
			if "sha256:"+hex.EncodeToString(hash.Sum(nil)) != d {
				return nil, fmt.Errorf("blob %s does not match its content", d)
			}
			l.blobs[d] = blobRange{pos, h.Size}
		} else if key == "oci-layout" || key == "index.json" {
			l.files[key], err = bounded(reader, h.Size)
			if err != nil {
				return nil, err
			}
		}
	}
	// No second tar hidden after the end marker; include normal zero padding in the archive hash.
	trailing := bufio.NewReader(input)
	buf := make([]byte, 32768)
	for {
		n, err := trailing.Read(buf)
		for _, b := range buf[:n] {
			if b != 0 {
				return nil, errors.New("unexpected data after tar end")
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if len(l.files["oci-layout"]) == 0 || len(l.files["index.json"]) == 0 {
		return nil, errors.New("missing OCI layout metadata")
	}
	l.archiveHash = hex.EncodeToString(digest.Sum(nil))
	success = true
	return l, nil
}
func safePath(s string) bool {
	return !strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "../") && s != ".." && !strings.ContainsAny(s, "\\:\x00")
}
func (l *layout) blob(d descriptor) (*io.SectionReader, error) {
	b, ok := l.blobs[d.Digest]
	if !ok || !isDigest(d.Digest) || d.Size == nil || b.size != *d.Size {
		return nil, fmt.Errorf("descriptor %q has no matching blob", d.Digest)
	}
	return io.NewSectionReader(l.file, b.offset, b.size), nil
}
func (l *layout) object(d descriptor, v any) error {
	r, err := l.blob(d)
	if err != nil {
		return err
	}
	raw, err := bounded(r, r.Size())
	if err != nil {
		return err
	}
	return readJSON(raw, v)
}
func (l *layout) images() (string, map[string]platformImage, error) {
	var top, index indexDoc
	if err := readJSON(l.files["index.json"], &top); err != nil || len(top.Manifests) != 1 || top.Manifests[0].MediaType != indexType {
		return "", nil, errors.New("expected exactly one image index")
	}
	id := top.Manifests[0]
	if err := l.object(id, &index); err != nil {
		return "", nil, err
	}
	out := map[string]platformImage{}
	for _, d := range index.Manifests {
		var platform map[string]string
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(d.Platform, &fields); err != nil {
			return "", nil, err
		}
		platform = map[string]string{}
		for _, k := range []string{"os", "architecture"} {
			var s string
			if err := json.Unmarshal(fields[k], &s); err != nil {
				return "", nil, err
			}
			platform[k] = s
		}
		key := platform["os"] + "/" + platform["architecture"]
		if d.MediaType != manifestType || (key != platforms[0] && key != platforms[1]) {
			return "", nil, fmt.Errorf("unexpected index entry for %s", key)
		}
		if _, ok := out[key]; ok {
			return "", nil, fmt.Errorf("repeated platform %s", key)
		}
		var m manifestDoc
		if err := l.object(d, &m); err != nil {
			return "", nil, err
		}
		if m.Layers == nil {
			return "", nil, errors.New("manifest missing layers")
		}
		for _, b := range append([]descriptor{m.Config}, m.Layers...) {
			if _, err := l.blob(b); err != nil {
				return "", nil, err
			}
		}
		out[key] = platformImage{d, m.Config, m.Layers}
	}
	if len(out) != 2 {
		return "", nil, errors.New("expected linux/amd64 and linux/arm64")
	}
	return id.Digest, out, nil
}

// OCI field names are case-sensitive. Unknown optional fields are allowed.
func (d *descriptor) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if raw, ok := fields["mediaType"]; ok {
		if err := json.Unmarshal(raw, &d.MediaType); err != nil {
			return err
		}
	}
	if err := json.Unmarshal(fields["digest"], &d.Digest); err != nil {
		return err
	}
	if err := json.Unmarshal(fields["size"], &d.Size); err != nil {
		return err
	}
	d.Platform = fields["platform"]
	return nil
}
func (d *indexDoc) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	return json.Unmarshal(fields["manifests"], &d.Manifests)
}

type manifestDoc struct {
	Config descriptor
	Layers []descriptor
}

func (m *manifestDoc) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if err := json.Unmarshal(fields["config"], &m.Config); err != nil {
		return err
	}
	return json.Unmarshal(fields["layers"], &m.Layers)
}

func readJSON(raw []byte, v any) error {
	if !utf8.Valid(raw) {
		return errors.New("invalid UTF-8 in release JSON")
	}
	return json.Unmarshal(raw, v)
}
