package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Helm sets each tar entry's modification time when it packages a chart.
// Normalize those timestamps before verification and publication so a retry
// of the same release produces the same OCI content layer.
func reproduciblePackage(path string) error {
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	name := filepath.Base(path)
	file, err := dir.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	stream, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer stream.Close()
	var dst bytes.Buffer
	compressed := gzip.NewWriter(&dst)
	out := tar.NewWriter(compressed)
	archive := tar.NewReader(stream)
	// Bound the expanded chart before copying a member, including a large
	// number of empty entries. The packaged gateway is well below this cap.
	const maxContent = 32 << 20
	var remaining int64 = maxContent
	entries := 0
	for {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		entries++
		if entries > 4096 || h.Size < 0 || h.Size > remaining {
			return fmt.Errorf("chart exceeds the package size or entry limit")
		}
		remaining -= h.Size
		h.ModTime = time.Unix(0, 0).UTC()
		h.AccessTime = time.Time{}
		h.ChangeTime = time.Time{}
		for _, key := range []string{"mtime", "atime", "ctime"} {
			delete(h.PAXRecords, key)
		}
		if err := out.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.CopyN(out, archive, h.Size); err != nil {
			return err
		}
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := compressed.Close(); err != nil {
		return err
	}
	return dir.WriteFile(name, dst.Bytes(), 0600)
}

func unknownManifest(line, ref string) bool {
	host, path, ok := strings.Cut(ref, "/")
	if !ok {
		return false
	}
	repo, tag, ok := strings.Cut(path, ":")
	if !ok {
		return false
	}
	scheme := "https"
	if hostname, _, err := net.SplitHostPort(host); err == nil && net.ParseIP(hostname).IsLoopback() {
		scheme = "http"
	}
	prefix := "Error: fetching manifest " + ref + ": GET " + scheme + "://" + host + "/v2/" + repo + "/manifests/" + tag + ": "
	code, ok := strings.CutPrefix(line, prefix)
	return ok && (strings.HasPrefix(code, "MANIFEST_UNKNOWN: ") || strings.HasPrefix(code, "NAME_UNKNOWN: "))
}

func chartPresent(ref, digest string, length int64) (bool, error) {
	cmd := exec.Command("crane", "manifest", "--", ref) // #nosec G204 G702 -- fixed executable and command, registry reference is a positional argument after --.
	var diag bytes.Buffer
	cmd.Stderr = &diag
	body, err := cmd.Output()
	if err != nil {
		lines := strings.Split(strings.TrimSpace(diag.String()), "\n")
		if _, ok := err.(*exec.ExitError); ok && unknownManifest(lines[len(lines)-1], ref) {
			return false, nil
		}
		return false, fmt.Errorf("cannot determine whether %s exists: %w", ref, err)
	}
	var manifest struct {
		SchemaVersion int `json:"schemaVersion"`
		Config        struct {
			MediaType string `json:"mediaType"`
		} `json:"config"`
		Layers []struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
			Size      int64  `json:"size"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		return false, fmt.Errorf("%s: %w", ref, err)
	}
	if manifest.SchemaVersion != 2 || manifest.Config.MediaType != "application/vnd.cncf.helm.config.v1+json" || len(manifest.Layers) != 1 {
		return false, fmt.Errorf("%s already exists with a different manifest", ref)
	}
	layer := manifest.Layers[0]
	if layer.MediaType != "application/vnd.cncf.helm.chart.content.v1.tar+gzip" || layer.Digest != digest || layer.Size != length {
		return false, fmt.Errorf("%s already exists with different chart content", ref)
	}
	return true, nil
}

func pushVerified(pkg, repository, version string, diag io.Writer) error {
	file, err := os.OpenInRoot(filepath.Dir(pkg), filepath.Base(pkg))
	if err != nil {
		return err
	}
	defer file.Close()
	sum := sha256.New()
	length, err := io.Copy(sum, file)
	if err != nil {
		return err
	}
	digest := fmt.Sprintf("sha256:%x", sum.Sum(nil))
	ref := repository + "/gateway:" + version
	exists, err := chartPresent(ref, digest, length)
	if err != nil {
		return err
	}
	if !exists {
		if _, err := helm(diag, "push", pkg, "oci://"+repository); err != nil {
			return err
		}
		exists, err = chartPresent(ref, digest, length)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("pushed %s is missing from %s", filepath.Base(pkg), ref)
		}
	}
	return nil
}
