package main

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

type platformRecord struct {
	Archive     string `json:"archive"`
	ArchiveHash string `json:"archive_sha256"`
	Manifest    string `json:"manifest_digest"`
}
type imageRecord struct {
	ArchiveHash string                    `json:"archive_sha256"`
	Index       string                    `json:"index_digest"`
	Platforms   map[string]platformRecord `json:"platforms"`
}

func blobPath(d string) string { return "blobs/sha256/" + strings.TrimPrefix(d, "sha256:") }
func compactJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
func platformMetadata(img platformImage) ([]byte, []byte, error) {
	platform, err := platformJSON(img.descriptor.Platform)
	if err != nil {
		return nil, nil, err
	}
	img.descriptor.Platform = platform
	idx := struct {
		Schema    int          `json:"schemaVersion"`
		MediaType string       `json:"mediaType"`
		Manifests []descriptor `json:"manifests"`
	}{2, indexType, []descriptor{img.descriptor}}
	index, err := compactJSON(idx)
	if err != nil {
		return nil, nil, err
	}
	layers := make([]string, 0, len(img.layers))
	for _, d := range img.layers {
		layers = append(layers, blobPath(d.Digest))
	}
	docker := struct {
		Config   string
		RepoTags []string
		Layers   []string
	}{blobPath(img.config.Digest), nil, layers}
	manifest, err := compactJSON([]any{docker})
	return index, manifest, err
}

// The previous PAX writer used USTAR for these short ASCII regular names.
// Preserve its device fields, numeric padding and 10 KiB record boundaries:
// consumers record the SHA-256 of each complete platform tar.
func writeEntry(w io.Writer, name string, r io.Reader, size int64) error {
	if len(name) > 100 || size < 0 || size > blobLimit {
		return errors.New("invalid platform tar member")
	}
	var header [512]byte
	copy(header[:100], name)
	copy(header[100:108], "0000644")
	copy(header[108:116], "0000000")
	copy(header[116:124], "0000000")
	copy(header[124:136], fmt.Sprintf("%011o", size))
	copy(header[136:148], "00000000000")
	copy(header[148:156], "        ")
	header[156] = tar.TypeReg
	copy(header[257:265], "ustar\x0000")
	var sum int
	for _, x := range header {
		sum += int(x)
	}
	copy(header[148:156], fmt.Sprintf("%06o\x00 ", sum))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	if _, err := io.CopyN(w, r, size); err != nil {
		return err
	}
	_, err := w.Write(make([]byte, (512-size%512)%512))
	return err
}
func (l *layout) writePlatform(file *os.File, img platformImage) (string, error) {
	hash := sha256.New()
	w := io.MultiWriter(file, hash)
	index, manifest, err := platformMetadata(img)
	if err != nil {
		return "", err
	}
	for _, x := range []struct {
		name string
		data []byte
	}{{"oci-layout", l.files["oci-layout"]}, {"index.json", index}, {"manifest.json", manifest}} {
		if err := writeEntry(w, x.name, bytes.NewReader(x.data), int64(len(x.data))); err != nil {
			return "", err
		}
	}
	unique := map[string]descriptor{}
	for _, d := range append([]descriptor{img.descriptor, img.config}, img.layers...) {
		unique[d.Digest] = d
	}
	keys := make([]string, 0, len(unique))
	for key := range unique {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		blob, err := l.blob(unique[key])
		if err != nil {
			return "", err
		}
		h := sha256.New()
		if err := writeEntry(w, blobPath(key), io.TeeReader(blob, h), blob.Size()); err != nil {
			return "", err
		}
		if "sha256:"+hex.EncodeToString(h.Sum(nil)) != key {
			return "", errors.New("source blob changed while writing")
		}
	}
	pos, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		return "", err
	}
	end := pos + 1024
	if _, err = w.Write(make([]byte, 1024+(10240-end%10240)%10240)); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
func (l *layout) split(out string) ([]byte, error) {
	index, images, err := l.images()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(out, 0700); err != nil { // #nosec G703 -- the positional destination is chosen by the caller; all children use its os.Root.
		return nil, err
	}
	dest, err := os.OpenRoot(out)
	if err != nil {
		return nil, err
	}
	defer dest.Close()
	stage := ".release-image-" + rand.Text()
	if err := dest.Mkdir(stage, 0700); err != nil {
		return nil, err
	}
	defer dest.RemoveAll(stage)
	record := imageRecord{l.archiveHash, index, map[string]platformRecord{}}
	names := []string{}
	for _, key := range platforms {
		name := strings.ReplaceAll(key, "/", "-") + ".oci.tar"
		file, err := dest.OpenFile(filepath.Join(stage, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		sum, err := l.writePlatform(file, images[key])
		err = errors.Join(err, file.Close())
		if err != nil {
			return nil, err
		}
		record.Platforms[key] = platformRecord{name, sum, images[key].descriptor.Digest}
		names = append(names, name)
	}
	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	if err := dest.WriteFile(filepath.Join(stage, "image.json"), raw, 0600); err != nil {
		return nil, err
	}
	if err := promote(dest, stage, names); err != nil {
		return nil, err
	}
	return raw, nil
}
func (l *layout) verify(want, recordPath string, requireArchive bool) error {
	index, images, err := l.images()
	if err != nil {
		return err
	}
	if index != want {
		return fmt.Errorf("the archive's index is not %s", want)
	}
	if recordPath == "" {
		if requireArchive {
			return errors.New("missing archive record")
		}
		return nil
	}
	data, err := boundedFile(recordPath)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := readJSON(data, &fields); err != nil {
		return err
	}
	var indexID, archiveID string
	if json.Unmarshal(fields["index_digest"], &indexID) != nil || indexID != want {
		return errors.New("record names another index")
	}
	if requireArchive || fields["archive_sha256"] != nil {
		if json.Unmarshal(fields["archive_sha256"], &archiveID) != nil || archiveID != l.archiveHash {
			return errors.New("archive differs from scanned file")
		}
	}
	var scanned map[string]map[string]json.RawMessage
	if err := json.Unmarshal(fields["platforms"], &scanned); err != nil || len(scanned) != len(images) {
		return errors.New("wrong scanned platforms")
	}
	for p, img := range images {
		var d string
		if json.Unmarshal(scanned[p]["manifest_digest"], &d) != nil || d != img.descriptor.Digest {
			return errors.New("the archive's platform manifests differ from the scanned ones")
		}
	}
	return nil
}

// The JSON record is the commit marker. Remove the old record before changing
// any archive and install the new record last. The directory lock serializes
// concurrent splits, including splits made from different source archives.
func promote(dest *os.Root, stage string, archives []string) error {
	release, err := lockOutput(dest)
	if err != nil {
		return err
	}
	defer release()
	names := append(slices.Clone(archives), "image.json")
	previous := map[string]bool{}
	for _, name := range names {
		info, err := dest.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("destination %s is not a regular file", name)
		}
		// A hard link backs up the current bytes without copying a release layer.
		if err := dest.Link(name, filepath.Join(stage, "previous-"+name)); err != nil {
			return err
		}
		previous[name] = true
	}
	if previous["image.json"] {
		if err := dest.Remove("image.json"); err != nil {
			return err
		}
	}
	var changed []string
	for _, name := range names {
		if err := dest.Rename(filepath.Join(stage, name), name); err != nil {
			var rollback error
			for _, written := range changed {
				if previous[written] {
					rollback = errors.Join(rollback, dest.Rename(filepath.Join(stage, "previous-"+written), written))
				} else {
					rollback = errors.Join(rollback, dest.Remove(written))
				}
			}
			// If the filesystem itself refuses recovery, leave no apparently valid
			// record. Another split can recompute all outputs from the source.
			if rollback == nil && previous["image.json"] {
				rollback = dest.Rename(filepath.Join(stage, "previous-image.json"), "image.json")
			}
			return errors.Join(err, rollback)
		}
		changed = append(changed, name)
	}
	return nil
}
