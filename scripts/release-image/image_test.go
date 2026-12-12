package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func fixtureJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	must(t, err)
	return data
}

type entry struct {
	name string
	data []byte
}
type testImage struct {
	index     string
	manifests map[string]string
	layers    map[string]string
	configs   map[string]string
	entries   []entry
}

func makeImage(t *testing.T, archs ...string) testImage {
	t.Helper()
	img := testImage{manifests: map[string]string{}, layers: map[string]string{}, configs: map[string]string{}}
	blobs := map[string]bool{}
	add := func(b []byte, m string) descriptor {
		digest := digestOf(b)
		if !blobs[digest] {
			blobs[digest] = true
			img.entries = append(img.entries, entry{blobPath(digest), b})
		}
		n := int64(len(b))
		return descriptor{Digest: digest, Size: &n, MediaType: m}
	}
	var platforms []descriptor
	for _, arch := range archs {
		config := add(fixtureJSON(t, map[string]string{"architecture": arch, "os": "linux"}), "application/vnd.oci.image.config.v1+json")
		layer := add([]byte("layer "+arch), "application/vnd.oci.image.layer.v1.tar+gzip")
		manifest := add(fixtureJSON(t, map[string]any{"schemaVersion": 2, "config": config, "layers": []descriptor{layer}}), manifestType)
		manifest.Platform = fixtureJSON(t, map[string]string{"os": "linux", "architecture": arch})
		platforms = append(platforms, manifest)
		img.manifests[arch] = manifest.Digest
		img.layers[arch] = layer.Digest
		img.configs[arch] = config.Digest
	}
	idx := add(fixtureJSON(t, indexDoc{platforms}), indexType)
	img.index = idx.Digest
	img.entries = append(img.entries, entry{"index.json", fixtureJSON(t, indexDoc{[]descriptor{idx}})}, entry{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)})
	return img
}
func writeLayout(t *testing.T, name string, entries []entry) {
	t.Helper()
	f, err := os.Create(name)
	must(t, err)
	w := tar.NewWriter(f)
	for _, e := range entries {
		must(t, w.WriteHeader(&tar.Header{Name: e.name, Mode: 0644, Size: int64(len(e.data))}))
		_, err := w.Write(e.data)
		must(t, err)
	}
	must(t, w.Close())
	must(t, f.Close())
}
func invoke(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	err := run(args, sourceRoot(), &buf)
	return buf.String(), err
}
func TestReleaseVersions(t *testing.T) {
	for _, s := range []string{"0.0.1-rc.1", "1.10.0-rc.12", "0.1.1"} {
		v, err := version("v" + s)
		must(t, err)
		if v != s {
			t.Fatal(v)
		}
	}
	for _, s := range []string{"v0.0.1-rc", "v0.0.1-rc.0", "v0.0.1-rc.01", "v0.0.1-beta.1", "v0.0.1-rc.1+build.5", "v0.0.1+build.5", "v01.0.0", "0.0.1", "v0.0.1\n", "v0.0.1; echo", "refs/tags/v0.0.1", "", "v1", "v1.4"} {
		for _, cmd := range []string{"version", "line"} {
			_, err := invoke(t, cmd, "--tag", s)
			if err == nil || strings.Contains(s, "+") && !strings.Contains(err.Error(), "build metadata") {
				t.Fatal(cmd, s, err)
			}
		}
	}
	for tag, line := range map[string]string{"v1.4.2": "1.4", "v0.10.0-rc.3": "0.10", "v2.0.1": "2.0"} {
		got, err := invoke(t, "line", "--tag", tag)
		must(t, err)
		if got != "release/"+line+"\n" {
			t.Fatal(got)
		}
	}
	real, err := invoke(t, "next")
	must(t, err)
	decl, err := os.ReadFile(filepath.Join(sourceRoot(), "release", "next-version"))
	must(t, err)
	if real != string(decl) {
		t.Fatal(real)
	}
	root := t.TempDir()
	must(t, os.Mkdir(filepath.Join(root, "release"), 0700))
	for text, want := range map[string]string{"1.2.3\n": "1.2.3", "1.2.3-rc.4\n": "1.2.3-rc.4", "1.2.3": "", "v1.2.3\n": "", "1.2.3\n1.2.4\n": "", "1.2\n": "", "\n": ""} {
		must(t, os.WriteFile(filepath.Join(root, "release", "next-version"), []byte(text), 0600))
		got, err := nextVersion(root)
		if (err != nil) != (want == "") || got != want {
			t.Fatal(text, got, err)
		}
	}
}
func TestSplitAndVerify(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "image.oci.tar")
	out := filepath.Join(dir, "out")
	img := makeImage(t, "amd64", "arm64")
	writeLayout(t, archive, img.entries)
	result, err := invoke(t, "split", archive, out)
	must(t, err)
	recordPath := filepath.Join(out, "image.json")
	data, err := os.ReadFile(recordPath)
	must(t, err)
	var record imageRecord
	must(t, json.Unmarshal(data, &record))
	raw, err := os.ReadFile(archive)
	must(t, err)
	if result != string(data) || record.Index != img.index || record.ArchiveHash != digestOf(raw)[7:] {
		t.Fatal("record drift")
	}
	for _, arch := range []string{"amd64", "arm64"} {
		info := record.Platforms["linux/"+arch]
		if info.Manifest != img.manifests[arch] || info.Archive != "linux-"+arch+".oci.tar" {
			t.Fatal(info)
		}
		file, err := os.ReadFile(filepath.Join(out, info.Archive))
		must(t, err)
		if digestOf(file)[7:] != info.ArchiveHash {
			t.Fatal("platform file digest")
		}
		tr := tar.NewReader(bytes.NewReader(file))
		files := map[string][]byte{}
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			must(t, err)
			files[h.Name], err = io.ReadAll(tr)
			must(t, err)
		}
		var docker []struct {
			Config string
			Layers []string
		}
		must(t, json.Unmarshal(files["manifest.json"], &docker))
		var idx indexDoc
		must(t, json.Unmarshal(files["index.json"], &idx))
		if len(files) != 6 || len(idx.Manifests) != 1 || idx.Manifests[0].Digest != info.Manifest || len(docker) != 1 || docker[0].Config != blobPath(img.configs[arch]) || !slices.Equal(docker[0].Layers, []string{blobPath(img.layers[arch])}) {
			t.Fatal("platform content drift", arch)
		}
		for _, d := range []string{info.Manifest, img.layers[arch], img.configs[arch]} {
			if digestOf(files[blobPath(d)]) != d {
				t.Fatal("blob drift", d)
			}
		}
	}
	text, err := invoke(t, "verify", archive, img.index, "--record", recordPath, "--require-archive-digest")
	must(t, err)
	if text != img.index+": intact, linux/amd64, linux/arm64\n" {
		t.Fatal(text)
	}
	_, err = invoke(t, "verify", archive, digestOf(nil))
	if err == nil {
		t.Fatal("accepted another index")
	}
	delete(record.Platforms, "linux/amd64")
	must(t, os.WriteFile(recordPath, fixtureJSON(t, record), 0600))
	if _, err = invoke(t, "verify", archive, img.index, "--record", recordPath); err == nil {
		t.Fatal("incomplete record")
	}
	zip := filepath.Join(dir, "image.gz")
	f, err := os.Create(zip)
	must(t, err)
	z := gzip.NewWriter(f)
	_, err = z.Write(raw)
	must(t, err)
	must(t, z.Close())
	must(t, f.Close())
	zresult, err := invoke(t, "split", zip, out)
	must(t, err)
	var zrecord imageRecord
	must(t, json.Unmarshal([]byte(zresult), &zrecord))
	compressed, err := os.ReadFile(zip)
	must(t, err)
	if zrecord.ArchiveHash != digestOf(compressed)[7:] {
		t.Fatal("compressed file hash")
	}
}
func TestRejectDamagedArchive(t *testing.T) {
	for _, kind := range []string{"corrupt", "missing", "unknown", "duplicate platform", "unreferenced", "traversal", "repeated member", "size mismatch", "case alias", "trailing"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			archs := []string{"amd64", "arm64"}
			switch kind {
			case "missing":
				archs = archs[:1]
			case "unknown":
				archs = append(archs, "unknown")
			case "duplicate platform":
				archs = append(archs, "amd64")
			}
			img := makeImage(t, archs...)
			switch kind {
			case "corrupt":
				img.entries[0].data = []byte("damaged")
			case "unreferenced":
				img.entries = append(img.entries, entry{blobPath(digestOf(nil)), []byte("changed")})
			case "traversal":
				img.entries = append(img.entries, entry{"../bad", nil})
			case "repeated member":
				img.entries = append(img.entries, img.entries[0])
			case "size mismatch", "case alias":
				for i, e := range img.entries {
					if e.name == "index.json" {
						if kind == "case alias" {
							img.entries[i].data = bytes.ReplaceAll(e.data, []byte("manifests"), []byte("MANIFESTS"))
						} else {
							var idx indexDoc
							must(t, json.Unmarshal(e.data, &idx))
							*idx.Manifests[0].Size++
							img.entries[i].data = fixtureJSON(t, idx)
						}
					}
				}
			}
			archive := filepath.Join(dir, "image.tar")
			writeLayout(t, archive, img.entries)
			if kind == "trailing" {
				f, err := os.OpenFile(archive, os.O_APPEND|os.O_WRONLY, 0600)
				must(t, err)
				_, err = f.Write([]byte("extra"))
				must(t, err)
				must(t, f.Close())
			}
			for _, cmd := range [][]string{{"split", archive, filepath.Join(dir, "out")}, {"verify", archive, img.index}} {
				if _, err := invoke(t, cmd...); err == nil {
					t.Fatal("accepted", cmd[0])
				}
			}
		})
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestAnonymousPrivacy(t *testing.T) {
	for _, tc := range []struct {
		token, listing int
		body           string
		ok             bool
	}{{200, 401, `{"token":"anonymous"}`, true}, {200, 403, `{"token":"anonymous"}`, true}, {200, 404, `{"token":"anonymous"}`, true}, {200, 200, `{"token":"anonymous"}`, false}, {200, 500, `{"token":"anonymous"}`, false}, {200, 429, `{"token":"anonymous"}`, false}, {500, 401, "", false}, {200, 401, "{}", false}, {401, 401, "", true}} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			client := anonymousClient()
			client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				status, body := tc.listing, ""
				switch r.URL.Path {
				case "/token":
					if r.URL.Scheme != "https" || r.URL.Host != "ghcr.io" || r.URL.Query().Get("service") != "ghcr.io" || r.URL.Query().Get("scope") != "repository:owner/gateway:pull" || r.Header.Get("Authorization") != "" {
						t.Fatal(r.URL)
					}
					status, body = tc.token, tc.body
				case "/v2/owner/gateway/tags/list":
					if tc.token == 200 && r.Header.Get("Authorization") != "Bearer anonymous" {
						t.Fatal("missing anonymous bearer")
					}
				default:
					t.Fatal(r.URL)
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})
			status, err := private("ghcr.io", "owner/gateway", client)
			if (err == nil) != tc.ok || tc.ok && status != tc.listing {
				t.Fatal(status, err)
			}
		})
	}
	for _, repo := range []string{"Owner/../x?", "owner/../name", "owner//name"} {
		if _, err := private("ghcr.io", repo, nil); err == nil {
			t.Fatal(repo)
		}
	}
}

// A package test launched by go test starts in this source directory.
func sourceRoot() string {
	root, err := filepath.Abs("../..")
	if err != nil {
		panic(err)
	}
	return root
}

func TestLegacyPlatformEncoding(t *testing.T) {
	in := json.RawMessage(`{ "os":"\u006cinux","architecture":"amd64", "os.features":["café","😀","\u007f"],"value":[1E3,1.0e-7,-0] }`)
	got, err := platformJSON(in)
	must(t, err)
	want := `{"os":"linux","architecture":"amd64","os.features":["caf\u00e9","\ud83d\ude00","\u007f"],"value":[1000.0,1e-07,0]}`
	if string(got) != want {
		t.Fatalf("platform JSON %s", got)
	}
}
func TestInvalidUTF8OptionalMetadata(t *testing.T) {
	dir := t.TempDir()
	img := makeImage(t, "amd64", "arm64")
	for n, e := range img.entries {
		if e.name == "index.json" {
			raw := append([]byte(`{"optional":"`), 0xff)
			raw = append(raw, []byte(`",`)...)
			img.entries[n].data = append(raw, e.data[1:]...)
		}
	}
	path := filepath.Join(dir, "image.tar")
	writeLayout(t, path, img.entries)
	if _, err := invoke(t, "verify", path, img.index); err == nil || !strings.Contains(err.Error(), "expected exactly one image index") {
		t.Fatal("accepted malformed index", err)
	}
}

func TestSigningRecordIsUnambiguous(t *testing.T) {
	d := func(s string) string { return "sha256:" + strings.Repeat(s, 64) }
	raw := fmt.Sprintf(`{"index_digest":"%s","platforms":{"linux/amd64":{"manifest_digest":"%s"},"linux/arm64":{"manifest_digest":"%s"}}}`, d("0"), d("1"), d("2"))
	ids, _, err := recordedDigests([]byte(raw))
	if err != nil || strings.Join(ids, " ") != strings.Join([]string{d("0"), d("1"), d("2")}, " ") {
		t.Fatal(ids, err)
	}
	for _, bad := range []string{strings.Replace(raw, `"index_digest":`, `"index_digest":"wrong","index_digest":`, 1), strings.Replace(raw, `"linux/amd64":`, `"linux/amd64":{},"linux/amd64":`, 1), strings.Replace(raw, `"manifest_digest":`, `"manifest_digest":"wrong","manifest_digest":`, 1), strings.Replace(raw, "index_digest", "INDEX_DIGEST", 1), strings.Replace(raw, d("2"), d("1"), 1), raw + "{}", string([]byte{0xff})} {
		if _, _, err := recordedDigests([]byte(bad)); err == nil {
			t.Fatal("accepted ambiguous or invalid record", bad)
		}
	}
}
