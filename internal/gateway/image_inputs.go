package gateway

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// Image inputs per target. Every route translated through the
// canonical chat format carries an image as a Chat Completions image_url
// part. A data URL becomes the provider's own bytes (Anthropic base64
// source, Gemini inlineData, Converse bytes), as before. With
// image_input_translation, a reference the provider fetches itself passes
// through: an https URL to Anthropic (a url source, fetched from the public
// internet), and gs:// to Gemini and Vertex (fileData) or s3:// to Bedrock
// (s3Location) only under an operator prefix of image_inputs.
// reference_prefixes: those are read with the gateway's own credentials, so
// a caller must not name any object they can read. Gemini Files API URIs
// name files of the provider project every team shares and are refused.
// Any other URL to a target that needs bytes is refused with 400
// image_url_requires_download, unless image_url_download lets the gateway
// fetch it first (imageFetcher). An image is never dropped.

// imageOptions say how an encoder treats image references; the zero value
// is the behavior before this change (data URLs only).
type imageOptions struct {
	refs     bool
	protocol string
	// prefixes are image_inputs.reference_prefixes.
	prefixes []string
	// files say how a Gemini target treats file parts; the options
	// travel together because both shape the same content blocks.
	files fileOptions
}

// imageInputError is a refusal of an image the client can fix: answered
// with 400 and its code when no target accepts the request.
type imageInputError struct {
	code, message string
}

func (e *imageInputError) Error() string { return e.message }

func imageRefused(code, format string, args ...any) error {
	return &imageInputError{code: code, message: fmt.Sprintf(format, args...)}
}

// imageFormats are the formats every provider family here accepts.
var imageFormats = map[string]bool{"png": true, "jpeg": true, "gif": true, "webp": true}

// imageFormatOf is the format named by a path's extension, or "".
func imageFormatOf(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".png":
		return "png"
	case ".jpg", ".jpeg":
		return "jpeg"
	case ".gif":
		return "gif"
	case ".webp":
		return "webp"
	}
	return ""
}

// imageReference reports whether u is a reference the target's provider
// fetches itself (ref), whether it may be sent (allowed), and the image
// format its path names ("" when unknown). A reference is never downloaded.
func imageReference(protocol, u string, prefixes []string) (format string, ref, allowed bool) {
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return "", false, false
	}
	format = imageFormatOf(parsed.Path)
	listed := false
	for _, p := range prefixes {
		listed = listed || strings.HasPrefix(u, p)
	}
	switch protocol {
	case "anthropic":
		return format, parsed.Scheme == "https", parsed.Scheme == "https"
	case "gemini":
		if parsed.Scheme == "gs" {
			return format, true, listed && format != ""
		}
		// A Files API URI names a file of the provider project every team
		// shares, which the gateway does not own: refused, as on Decisions.
		if parsed.Scheme == "https" && parsed.Host == "generativelanguage.googleapis.com" && strings.Contains(parsed.Path, "/files/") {
			return format, true, false
		}
	case "bedrock":
		return format, parsed.Scheme == "s3", parsed.Scheme == "s3" && listed && format != ""
	}
	return "", false, false
}

// needsImageBytes is a protocol whose encoder takes an image only as bytes
// or as one of its own references, so a server-side download can help.
func needsImageBytes(protocol string) bool {
	return protocol == "gemini" || protocol == "bedrock"
}

// imagePart is one image_url part, its URL decoded.
func imageURLOf(part map[string]json.RawMessage) (string, bool) {
	var kind string
	if json.Unmarshal(part["type"], &kind) != nil || kind != "image_url" {
		return "", false
	}
	var image struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(part["image_url"], &image) != nil {
		return "", false
	}
	return image.URL, true
}

// imageBlock maps one image URL to the block contentBlocks returns: a
// Converse image with bytes for a data URL (what every encoder reads), or
// with image references on, the target's own reference.
func imageBlock(u string, opts imageOptions) (map[string]any, error) {
	if format, data, ok := dataURL(u); ok {
		return map[string]any{"image": map[string]any{"format": format, "source": map[string]string{"bytes": data}}}, nil
	}
	if !opts.refs {
		return nil, errors.New("images must be data URLs (png, jpeg, gif or webp)")
	}
	if strings.HasPrefix(u, "data:") {
		return nil, imageRefused("image_format_unsupported", "image data URLs must be base64 png, jpeg, gif or webp")
	}
	format, ok, allowed := imageReference(opts.protocol, u, opts.prefixes)
	if !ok {
		return nil, imageRefused("image_url_requires_download", "this provider needs the image's bytes: send a data URL (png, jpeg, gif or webp) or a reference it fetches itself; the gateway does not download image URLs for it")
	}
	if !allowed {
		if opts.protocol != "anthropic" && format == "" && !strings.HasPrefix(u, "https://") {
			return nil, imageRefused("image_format_unsupported", "a storage image reference needs a .png, .jpg, .jpeg, .gif or .webp path")
		}
		return nil, imageRefused("image_reference_not_allowed", "this image reference is not under an operator-approved prefix (image_inputs.reference_prefixes); Gemini Files API URIs are never accepted; send a data URL instead")
	}
	switch opts.protocol {
	case "bedrock":
		return map[string]any{"image": map[string]any{"format": format, "source": map[string]any{"s3Location": map[string]string{"uri": u}}}}, nil
	case "gemini":
		return map[string]any{"imageRef": map[string]string{"fileUri": u, "mimeType": "image/" + format}}, nil
	default:
		return map[string]any{"imageRef": map[string]string{"url": u}}, nil
	}
}

// --- server-side download (image_url_download) ---

// imageFetcher downloads https image URLs for one request. Every address a
// name resolves to is checked, and the connection is made to the address
// that was checked, so a second resolution cannot point it elsewhere (DNS
// rebinding). Each redirect is checked the same way.
type imageFetcher struct {
	settings config.ImageDownloadConfig
	resolve  func(ctx context.Context, host string) ([]netip.Addr, error)
	blocked  func(netip.Addr) bool
	// port allows a destination port: 443 only in production.
	port    func(string) bool
	roots   *tls.Config // tests only: trust a local TLS server
	fetched map[string]string
	failed  map[string]error
	count   int
	total   int
}

// imageDownloadTotal bounds the bytes one request downloads, whatever
// max_images and max_bytes allow.
const imageDownloadTotal = 32 << 20

func (s *Server) newImageFetcher(c *config.Config) *imageFetcher {
	f := &imageFetcher{settings: c.ImageInputs.Download, resolve: lookupImageHost, blocked: blockedImageAddr, port: httpsPortOnly, fetched: map[string]string{}, failed: map[string]error{}}
	if s.imageFetcherHook != nil {
		s.imageFetcherHook(f)
	}
	return f
}

func httpsPortOnly(port string) bool { return port == "443" }

func lookupImageHost(ctx context.Context, host string) ([]netip.Addr, error) {
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	return addrs, nil
}

// blockedPrefixes are the ranges a download never reaches, beyond what the
// netip predicates name: shared address space, benchmark, IETF and
// documentation ranges, and IPv6 transition prefixes that embed an IPv4
// address (NAT64, 6to4, Teredo) or route to a local one.
var blockedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "255.255.255.255/32",
		"::/96", "::ffff:0:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48", "2001::/32", "2001:db8::/32", "2002::/16", "100::/64", "fc00::/7", "fec0::/10"} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

// blockedImageAddr refuses every address that is not a public unicast one:
// loopback, private, link-local (169.254.169.254 and fd00:ec2::254, the
// cloud metadata services, included), multicast, unspecified and the
// special ranges above. An IPv4-mapped IPv6 address is judged as IPv4.
func blockedImageAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

var (
	errImageAddressRefused = errors.New("image host resolves to an address the gateway does not reach")
	errImagePortRefused    = errors.New("image URL uses a port other than 443")
)

// dial resolves host, refuses it unless every address is public, and
// connects to the first address that answers, never resolving again.
func (f *imageFetcher) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if f.port != nil && !f.port(port) {
		return nil, errImagePortRefused
	}
	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else if addrs, err = f.resolve(ctx, host); err != nil {
		return nil, fmt.Errorf("image host does not resolve")
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("image host does not resolve")
	}
	for _, a := range addrs {
		if f.blocked(a) {
			return nil, errImageAddressRefused
		}
	}
	var d net.Dialer
	var last error
	for _, a := range addrs {
		conn, err := d.DialContext(ctx, network, net.JoinHostPort(a.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

// fetch downloads one image and returns it as a data URL.
func (f *imageFetcher) fetch(ctx context.Context, raw string) (string, error) {
	if out, ok := f.fetched[raw]; ok {
		return out, nil
	}
	if err, ok := f.failed[raw]; ok {
		return "", err
	}
	out, err := f.download(ctx, raw)
	if err != nil {
		if f.failed == nil {
			f.failed = map[string]error{}
		}
		f.failed[raw] = err
		return "", err
	}
	f.fetched[raw] = out
	return out, nil
}

func (f *imageFetcher) download(ctx context.Context, raw string) (string, error) {
	if f.count >= f.settings.EffectiveMaxImages() {
		return "", imageRefused("image_download_refused", "the request has more image URLs than the gateway downloads (image_inputs.download.max_images %d)", f.settings.EffectiveMaxImages())
	}
	f.count++
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", imageRefused("image_download_refused", "only https image URLs without credentials are downloaded")
	}
	ctx, cancel := context.WithTimeout(ctx, f.settings.TimeoutDuration())
	defer cancel()
	transport := &http.Transport{
		// Never an environment proxy: it would connect to the image host
		// itself, past the address checks.
		Proxy:                  nil,
		DialContext:            f.dial,
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    f.settings.TimeoutDuration(),
		ResponseHeaderTimeout:  f.settings.TimeoutDuration(),
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 64 << 10,
	}
	if f.roots != nil {
		transport.TLSClientConfig = f.roots.Clone()
	}
	defer transport.CloseIdleConnections()
	redirects := f.settings.EffectiveMaxRedirects()
	client := &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > redirects {
			return imageRefused("image_download_refused", "the image URL redirects more than %d times", redirects)
		}
		if req.URL.Scheme != "https" || req.URL.User != nil {
			return imageRefused("image_download_refused", "the image URL redirects to a URL that is not https")
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", imageRefused("image_download_refused", "the image URL is not valid")
	}
	req.Header.Set("Accept", "image/png, image/jpeg, image/gif, image/webp")
	req.Header.Set("User-Agent", "m7gtw-image-fetch")
	resp, err := client.Do(req)
	if err != nil {
		var refused *imageInputError
		switch {
		case errors.As(err, &refused):
			return "", refused
		case errors.Is(err, errImagePortRefused):
			return "", imageRefused("image_download_refused", "image URLs are downloaded from port 443 only")
		case errors.Is(err, errImageAddressRefused):
			return "", imageRefused("image_download_refused", "the image URL points to a private, loopback, link-local or reserved address")
		case errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil:
			return "", imageRefused("image_download_failed", "the image download did not finish within %s", f.settings.TimeoutDuration())
		}
		return "", imageRefused("image_download_failed", "the image could not be downloaded")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", imageRefused("image_download_failed", "the image URL answered %d", resp.StatusCode)
	}
	limit := f.settings.EffectiveMaxBytes()
	if resp.ContentLength > int64(limit) {
		return "", imageRefused("image_download_refused", "the image is larger than %d bytes", limit)
	}
	declared, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	format, ok := strings.CutPrefix(strings.ToLower(declared), "image/")
	if format == "jpg" {
		format = "jpeg"
	}
	if !ok || !imageFormats[format] {
		return "", imageRefused("image_download_refused", "the image URL did not answer a png, jpeg, gif or webp image")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return "", imageRefused("image_download_failed", "the image download was interrupted")
	}
	if len(body) > limit {
		return "", imageRefused("image_download_refused", "the image is larger than %d bytes", limit)
	}
	// The bytes must be the image the header says, not a page.
	if sniffed := http.DetectContentType(body); sniffed != "image/"+format {
		return "", imageRefused("image_download_refused", "the downloaded bytes are not the %s image the URL declared", format)
	}
	if f.total += len(body); f.total > imageDownloadTotal {
		return "", imageRefused("image_download_refused", "the request's images are larger than %d bytes together", imageDownloadTotal)
	}
	return "data:image/" + format + ";base64," + base64.StdEncoding.EncodeToString(body), nil
}

// inlineImages replaces, in a copy of messages, every image URL protocol
// cannot take as a reference with the downloaded image. changed is false
// when nothing was downloaded.
func (f *imageFetcher) inlineImages(ctx context.Context, raw json.RawMessage, protocol string, prefixes []string) (json.RawMessage, bool, error) {
	var messages []map[string]json.RawMessage
	if json.Unmarshal(raw, &messages) != nil {
		return raw, false, nil
	}
	changed := false
	for _, m := range messages {
		var parts []map[string]json.RawMessage
		if json.Unmarshal(m["content"], &parts) != nil {
			continue
		}
		touched := false
		for _, p := range parts {
			u, ok := imageURLOf(p)
			if !ok || strings.HasPrefix(u, "data:") {
				continue
			}
			if _, ref, _ := imageReference(protocol, u, prefixes); ref {
				continue
			}
			inline, err := f.fetch(ctx, u)
			if err != nil {
				return nil, false, err
			}
			var image map[string]json.RawMessage
			_ = json.Unmarshal(p["image_url"], &image)
			image["url"], _ = json.Marshal(inline)
			p["image_url"], _ = json.Marshal(image)
			touched = true
		}
		if touched {
			m["content"], _ = json.Marshal(parts)
			changed = true
		}
	}
	if !changed {
		return raw, false, nil
	}
	out, err := json.Marshal(messages)
	return out, err == nil, err
}

// withMessages is a shallow copy of body with its messages replaced.
func withMessages(body map[string]json.RawMessage, messages json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(body))
	for k, v := range body {
		out[k] = v
	}
	out["messages"] = messages
	return out
}

// imageDownloadSummary is the read-only view of the settings.
func imageDownloadSummary(c *config.Config) map[string]any {
	d := c.ImageInputs.Download
	return map[string]any{"image_input_translation": c.Features["image_input_translation"], "image_url_download": c.Features["image_url_download"],
		// The image_inputs block under its own name, YAML leaf names.
		"image_inputs": map[string]any{
			"download":           map[string]any{"max_bytes": d.EffectiveMaxBytes(), "timeout": d.TimeoutDuration().String(), "max_redirects": d.EffectiveMaxRedirects(), "max_images": d.EffectiveMaxImages()},
			"reference_prefixes": append([]string{}, c.ImageInputs.ReferencePrefixes...),
		},
		"references": map[string]any{"anthropic": "https URL", "gemini": "gs:// under reference_prefixes, with an image extension", "bedrock": "s3:// under reference_prefixes, with an image extension"}}
}
