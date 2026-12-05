package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

type inlineBundle struct {
	HTML []byte
	CSP  string
	// parts lays the page out as the index's own fragments around the two
	// inlined members, which each request then reads in place from the
	// embedded files, so the ~2 MB page is not held on the heap for the life
	// of the process. Nil when a member was normalized or the layout
	// does not spell HTML exactly; HTML is then served as built.
	parts []inlinePart
}

// inlinePart is literal bytes (index fragments and the inline tags), or a
// bundle member of the given size read from the bundle's file system.
type inlinePart struct {
	data []byte
	file string
	size int64
}

var scriptTag = lazyregexp.New(`<script\s+type="module"(?:\s+crossorigin(?:="[^"]*")?)?\s+src="([^"]+)"></script>`)
var cssTag = lazyregexp.New(`<link\s+rel="stylesheet"(?:\s+crossorigin(?:="[^"]*")?)?\s+href="([^"]+)"\s*/?>`)
var scriptCount = lazyregexp.New(`(?i)<script\b`)
var otherReference = lazyregexp.New(`(?i)\b(?:src|href)\s*=`)
var safeAsset = lazyregexp.New(`^assets/[A-Za-z0-9_-]+\.(?:js|css)$`)
var cssURL = lazyregexp.New(`(?i)url\(\s*["']?([^\s"')]+)`)

func boundedFile(root fs.FS, name string, max int) ([]byte, error) {
	info, err := fs.Stat(root, name)
	if err != nil || info.IsDir() || info.Size() > int64(max) {
		return nil, fmt.Errorf("invalid or oversized UI bundle member %s", name)
	}
	data, err := fs.ReadFile(root, name)
	if err != nil || len(data) > max {
		return nil, fmt.Errorf("cannot read UI bundle member %s", name)
	}
	return data, nil
}

func hashSource(data []byte) string {
	digest := sha256.Sum256(data)
	return "'sha256-" + base64.StdEncoding.EncodeToString(digest[:]) + "'"
}

func prepareInlineBundle(root fs.FS) (inlineBundle, error) {
	manifestRaw, err := boundedFile(root, "asset-manifest.json", 64<<10)
	if err != nil {
		return inlineBundle{}, err
	}
	var manifest map[string]struct {
		File           string   `json:"file"`
		CSS            []string `json:"css"`
		Imports        []string `json:"imports"`
		DynamicImports []string `json:"dynamicImports"`
		Assets         []string `json:"assets"`
		IsEntry        bool     `json:"isEntry"`
	}
	if json.Unmarshal(manifestRaw, &manifest) != nil || len(manifest) != 1 {
		return inlineBundle{}, errors.New("UI build must contain one closed entry bundle")
	}
	entry, ok := manifest["index.html"]
	if !ok || !entry.IsEntry || len(entry.CSS) != 1 || len(entry.Imports) != 0 || len(entry.DynamicImports) != 0 || len(entry.Assets) != 0 || !safeAsset.MatchString(entry.File) || !strings.HasSuffix(entry.File, ".js") || !safeAsset.MatchString(entry.CSS[0]) || !strings.HasSuffix(entry.CSS[0], ".css") {
		return inlineBundle{}, errors.New("UI build contains unsupported chunks or external assets")
	}
	index, err := boundedFile(root, "index.html", 64<<10)
	if err != nil {
		return inlineBundle{}, err
	}
	scripts := scriptTag.FindAllSubmatch(index, -1)
	styles := cssTag.FindAllSubmatch(index, -1)
	if len(scripts) != 1 || len(styles) != 1 || len(scriptCount.FindAll(index, -1)) != 1 || string(scripts[0][1]) != "/ui/"+entry.File || string(styles[0][1]) != "/ui/"+entry.CSS[0] {
		return inlineBundle{}, errors.New("UI HTML references do not match the closed bundle manifest")
	}
	skeleton := scriptTag.ReplaceAll(index, nil)
	skeleton = cssTag.ReplaceAll(skeleton, nil)
	if otherReference.Match(skeleton) {
		return inlineBundle{}, errors.New("UI HTML contains an unsupported resource reference")
	}
	script, err := boundedFile(root, entry.File, 4<<20)
	if err != nil {
		return inlineBundle{}, err
	}
	css, err := boundedFile(root, entry.CSS[0], 1<<20)
	if err != nil {
		return inlineBundle{}, err
	}
	if !utf8.Valid(script) || !utf8.Valid(css) {
		return inlineBundle{}, errors.New("UI bundle must contain valid UTF-8")
	}
	rawScript, rawCSS := script, css
	normalize := strings.NewReplacer("\r\n", "\n", "\r", "\n")
	script = []byte(normalize.Replace(string(script)))
	css = []byte(normalize.Replace(string(css)))
	if strings.Contains(strings.ToLower(string(script)), "</script") || strings.Contains(strings.ToLower(string(css)), "</style") || strings.Contains(strings.ToLower(string(css)), "@import") {
		return inlineBundle{}, errors.New("UI inline bundle contains an unsafe closing tag or stylesheet import")
	}
	for _, match := range cssURL.FindAllSubmatch(css, -1) {
		value := strings.ToLower(string(match[1]))
		if !strings.HasPrefix(value, "data:") && !strings.HasPrefix(value, "#") {
			return inlineBundle{}, errors.New("UI stylesheet depends on an external asset")
		}
	}
	html := strings.Replace(string(index), string(scripts[0][0]), "<script type=\"module\">"+string(script)+"</script>", 1)
	html = strings.Replace(html, string(styles[0][0]), "<style>"+string(css)+"</style>", 1)
	csp := "default-src 'none'; script-src " + hashSource(script) + "; script-src-attr 'none'; style-src " + hashSource(css) + "; style-src-attr 'none'; img-src 'self' data:; media-src blob:; font-src 'self' data:; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'; object-src 'none'"
	bundle := inlineBundle{HTML: []byte(html), CSP: csp}
	// Served in place only when the members' validated bytes are the files'
	// own (nothing normalized) and the layout spells exactly this page.
	if bytes.Equal(rawScript, script) && bytes.Equal(rawCSS, css) && readableInPlace(root, entry.File, len(script)) && readableInPlace(root, entry.CSS[0], len(css)) {
		members := map[string][]byte{entry.File: script, entry.CSS[0]: css}
		parts := layoutInline(index, scripts[0][0], styles[0][0], inlinePart{file: entry.File, size: int64(len(script))}, inlinePart{file: entry.CSS[0], size: int64(len(css))})
		if spells(parts, members, bundle.HTML) {
			bundle.parts = parts
		}
	}
	return bundle, nil
}

// layoutInline places each member where the index has its tag: the same
// substitution as the strings.Replace calls above when each tag's first
// occurrence is the index's own, which spells checks.
func layoutInline(index, scriptRef, styleRef []byte, script, css inlinePart) []inlinePart {
	s, c := bytes.Index(index, scriptRef), bytes.Index(index, styleRef)
	if s < 0 || c < 0 {
		return nil
	}
	type slot struct {
		at, end     int
		open, close string
		member      inlinePart
	}
	first := slot{s, s + len(scriptRef), `<script type="module">`, "</script>", script}
	second := slot{c, c + len(styleRef), "<style>", "</style>", css}
	if c < s {
		first, second = second, first
	}
	if first.end > second.at {
		return nil
	}
	literal := func(parts ...[]byte) inlinePart {
		data := bytes.Join(parts, nil)
		return inlinePart{data: data, size: int64(len(data))}
	}
	return []inlinePart{
		literal(index[:first.at], []byte(first.open)), first.member,
		literal([]byte(first.close), index[first.end:second.at], []byte(second.open)), second.member,
		literal([]byte(second.close), index[second.end:]),
	}
}

// spells proves that the parts, with the members' validated bytes, are
// exactly the page that was built and hashed.
func spells(parts []inlinePart, members map[string][]byte, html []byte) bool {
	if parts == nil {
		return false
	}
	at := 0
	for _, p := range parts {
		chunk := p.data
		if p.file != "" {
			chunk = members[p.file]
		}
		if int64(len(chunk)) != p.size || !bytes.HasPrefix(html[at:], chunk) {
			return false
		}
		at += len(chunk)
	}
	return at == len(html)
}

// readableInPlace reports whether a member can be served by offset from the
// bundle's file system, at the size that was validated.
func readableInPlace(root fs.FS, name string, size int) bool {
	f, err := root.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	_, ok := f.(io.ReaderAt)
	return ok && err == nil && info.Size() == int64(size)
}

// page returns the served HTML: in place from root when the bundle has a
// layout, otherwise the bytes that were built. The caller closes it.
func (b inlineBundle) page(root fs.FS) (io.ReadSeeker, func(), error) {
	if b.parts == nil {
		return bytes.NewReader(b.HTML), func() {}, nil
	}
	var files []fs.File
	closeAll := func() {
		for _, f := range files {
			_ = f.Close()
		}
	}
	page := inlinePage{parts: b.parts, readers: make([]io.ReaderAt, len(b.parts))}
	for i, p := range b.parts {
		if p.file == "" {
			page.readers[i] = bytes.NewReader(p.data)
		} else {
			f, err := root.Open(p.file)
			if err != nil {
				closeAll()
				return nil, nil, err
			}
			files = append(files, f)
			info, err := f.Stat()
			reader, ok := f.(io.ReaderAt)
			if err != nil || !ok || info.Size() != p.size {
				closeAll()
				return nil, nil, fmt.Errorf("UI bundle member %s changed after validation", p.file)
			}
			page.readers[i] = reader
		}
		page.size += p.size
	}
	return io.NewSectionReader(page, 0, page.size), closeAll, nil
}

// inlinePage reads the concatenation of its parts by offset.
type inlinePage struct {
	parts   []inlinePart
	readers []io.ReaderAt
	size    int64
}

func (p inlinePage) ReadAt(buf []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	n := 0
	start := int64(0)
	for i, part := range p.parts {
		end := start + part.size
		if n < len(buf) && off+int64(n) < end && off+int64(n) >= start {
			want := min(int64(len(buf)-n), end-(off+int64(n)))
			got, err := p.readers[i].ReadAt(buf[n:n+int(want)], off+int64(n)-start)
			n += got
			if int64(got) < want {
				if err == nil || err == io.EOF {
					err = io.ErrUnexpectedEOF
				}
				return n, err
			}
		}
		start = end
	}
	if n < len(buf) {
		return n, io.EOF
	}
	return n, nil
}

var inlineOnce sync.Once
var compiledInline inlineBundle
var compiledInlineError error

func embeddedInline() (inlineBundle, error) {
	inlineOnce.Do(func() {
		root, err := fs.Sub(assets, "dist")
		if err != nil {
			compiledInlineError = err
			return
		}
		compiledInline, compiledInlineError = prepareInlineBundle(root)
		if compiledInline.parts != nil {
			// The page is read from the embedded files on each request.
			compiledInline.HTML = nil
		}
	})
	return compiledInline, compiledInlineError
}

// ContentSecurityPolicy authorizes only the exact inline JS/CSS of this build.
func ContentSecurityPolicy() (string, error) { bundle, err := embeddedInline(); return bundle.CSP, err }
