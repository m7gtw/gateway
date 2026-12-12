package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

type recordedFields map[string]json.RawMessage

// A release record can establish only one value per literal field name.
func (fields *recordedFields) UnmarshalJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	open, err := dec.Token()
	if err != nil || open != json.Delim('{') {
		return errors.New("expected release record object")
	}
	*fields = recordedFields{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok || (*fields)[key] != nil {
			return errors.New("duplicate release record field")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
		(*fields)[key] = value
	}
	_, err = dec.Token()
	return err
}

func recordedDigests(raw []byte) ([]string, string, error) {
	var fields recordedFields
	if err := readJSON(raw, &fields); err != nil {
		return nil, "", err
	}
	var index string
	if json.Unmarshal(fields["index_digest"], &index) != nil || !isDigest(index) {
		return nil, "", errors.New("image.json has no valid index digest")
	}
	var manifests recordedFields
	if json.Unmarshal(fields["platforms"], &manifests) != nil || len(manifests) != len(platforms) {
		return nil, "", errors.New("expected both platform manifests")
	}
	ids := []string{index}
	for _, platform := range platforms {
		var fields recordedFields
		var id string
		if json.Unmarshal(manifests[platform], &fields) != nil || json.Unmarshal(fields["manifest_digest"], &id) != nil || !isDigest(id) || slices.Contains(ids, id) {
			return nil, "", fmt.Errorf("invalid or repeated manifest digest for %s", platform)
		}
		ids = append(ids, id)
	}
	var archive string
	if fields["archive_sha256"] != nil && (json.Unmarshal(fields["archive_sha256"], &archive) != nil || !isDigest("sha256:"+archive)) {
		return nil, "", errors.New("invalid archive digest")
	}
	return ids, archive, nil
}

// signingInputs checks every predicate before the first signing operation.
// Print only canonical digests. The caller signs the two private copies so a
// change to a downloaded SBOM after validation cannot change the attestation.
func signingInputs(imageDir, sbomDir, privateDir string, expected []string, out io.Writer) error {
	img, err := os.OpenRoot(imageDir)
	if err != nil {
		return err
	}
	defer img.Close()
	file, err := regularAt(img, "image.json")
	if err != nil {
		return err
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil {
		return err
	}
	raw, err := bounded(file, st.Size())
	if err != nil {
		return err
	}
	ids, _, err := recordedDigests(raw)
	if err != nil {
		return err
	}
	// Resolve both children from the content-addressed OCI index. A valid
	// record-level index digest alone cannot authenticate its separate ID fields.
	archive, err := regularAt(img, "image.oci.tar")
	if err != nil {
		return err
	}
	layout, err := readLayoutFile(archive, privateDir)
	if err != nil {
		return err
	}
	defer layout.file.Close()
	index, manifests, err := layout.images()
	if err != nil {
		return err
	}
	if index != ids[0] {
		return errors.New("signing index differs from image archive")
	}
	for i, p := range platforms {
		if manifests[p].descriptor.Digest != ids[i+1] {
			return fmt.Errorf("recorded platform manifest for %s differs from verified index", p)
		}
	}
	src, err := os.OpenRoot(sbomDir)
	if err != nil {
		return fmt.Errorf("missing SBOM directory: %w", err)
	}
	defer src.Close()
	dst, err := os.OpenRoot(privateDir)
	if err != nil {
		return err
	}
	defer dst.Close()
	for i, platform := range platforms {
		arch := strings.TrimPrefix(platform, "linux/")
		name := "sbom-linux-" + arch + ".cdx.json"
		if expected[i] == "" {
			return fmt.Errorf("set SBOM_%s_SHA256 to the scan job digest", strings.ToUpper(arch))
		}
		if err := snapshotPredicate(src, dst, name, expected[i]); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(out, strings.Join(ids, " "))
	return err
}
func snapshotPredicate(src, dst *os.Root, name, want string) error {
	const maxSBOM = 256 << 20
	if !isDigest("sha256:" + want) {
		return fmt.Errorf("%s differs from the expected SHA-256", name)
	}
	in, err := regularAt(src, name)
	if err != nil {
		return fmt.Errorf("missing or invalid %s: %w", name, err)
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	if st.Size() <= 0 || st.Size() > maxSBOM {
		return fmt.Errorf("invalid size for %s", name)
	}
	copy, err := dst.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, writeErr := io.Copy(io.MultiWriter(copy, hash), io.LimitReader(in, st.Size()+1))
	if err := errors.Join(writeErr, copy.Close()); err != nil {
		return err
	}
	if n != st.Size() || fmt.Sprintf("%x", hash.Sum(nil)) != want {
		return fmt.Errorf("%s differs from the digest its scan job stated", name)
	}
	return nil
}
