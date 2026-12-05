package gateway

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"io"
	"strings"
)

// quotaImage is one image of a request, as the reservation sees it: a URL
// the provider fetches, or inline bytes whose header gave its size. The
// size is zero when the header could not be read.
type quotaImage struct {
	url           bool
	width, height int64
}

// quotaImageSignatures are the leading bytes of the image formats the
// providers take (PNG, JPEG, GIF, WebP).
var quotaImageSignatures = map[string]func([]byte) bool{
	"image/png":  func(b []byte) bool { return bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")) },
	"image/jpeg": func(b []byte) bool { return bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}) },
	"image/gif": func(b []byte) bool {
		return bytes.HasPrefix(b, []byte("GIF87a")) || bytes.HasPrefix(b, []byte("GIF89a"))
	},
	"image/webp": func(b []byte) bool { return len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP" },
}

// quotaImageBytes says base64 data starts with the signature of the image
// format its MIME type declares, so a video or a document cannot pass as
// an image reserved at the image ceiling.
func quotaImageBytes(mime, encoded string) bool {
	match, known := quotaImageSignatures[mime]
	if !known || len(encoded) < 16 {
		return false
	}
	head, err := base64.StdEncoding.DecodeString(encoded[:16])
	return err == nil && match(head)
}

// quotaInlineImage checks inline image data and reads its size from the
// header, streaming the base64 so a JPEG's size can sit after large
// metadata segments without decoding the whole image.
func quotaInlineImage(mime, encoded string) (quotaImage, bool) {
	if !quotaImageBytes(mime, encoded) {
		return quotaImage{}, false
	}
	r := bufio.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded)))
	var w, h int64
	switch mime {
	case "image/png":
		w, h = quotaPNGSize(r)
	case "image/jpeg":
		w, h = quotaJPEGSize(r)
	case "image/gif":
		w, h = quotaGIFSize(r)
	case "image/webp":
		w, h = quotaWebPSize(r)
	}
	if w <= 0 || h <= 0 {
		w, h = 0, 0
	}
	return quotaImage{width: w, height: h}, true
}

// quotaPNGSize reads the IHDR chunk, which the PNG specification places
// first.
func quotaPNGSize(r io.Reader) (int64, int64) {
	var head [24]byte
	if _, err := io.ReadFull(r, head[:]); err != nil || string(head[12:16]) != "IHDR" {
		return 0, 0
	}
	return int64(binary.BigEndian.Uint32(head[16:20])), int64(binary.BigEndian.Uint32(head[20:24]))
}

// quotaGIFSize reads the logical screen and the first frame, and keeps the
// larger extent: a frame may reach past its screen, and decoders such as
// Pillow grow the image to cover it. Extension blocks before the frame are
// skipped; a frame that cannot be reached leaves the size unknown.
func quotaGIFSize(r *bufio.Reader) (int64, int64) {
	var head [13]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, 0
	}
	w, h := int64(binary.LittleEndian.Uint16(head[6:8])), int64(binary.LittleEndian.Uint16(head[8:10]))
	if flags := head[10]; flags&0x80 != 0 {
		// The global color table: 3 bytes per entry, 2^(n+1) entries.
		if _, err := r.Discard(3 << (flags&0x07 + 1)); err != nil {
			return 0, 0
		}
	}
	for {
		block, err := r.ReadByte()
		if err != nil {
			return 0, 0
		}
		switch block {
		case 0x2c:
			var frame [8]byte
			if _, err := io.ReadFull(r, frame[:]); err != nil {
				return 0, 0
			}
			left, top := int64(binary.LittleEndian.Uint16(frame[0:2])), int64(binary.LittleEndian.Uint16(frame[2:4]))
			fw, fh := int64(binary.LittleEndian.Uint16(frame[4:6])), int64(binary.LittleEndian.Uint16(frame[6:8]))
			return max(w, left+fw), max(h, top+fh)
		case 0x21:
			// An extension: its label, then sub-blocks up to a zero length.
			if _, err := r.Discard(1); err != nil {
				return 0, 0
			}
			for {
				n, err := r.ReadByte()
				if err != nil {
					return 0, 0
				}
				if n == 0 {
					break
				}
				if _, err := r.Discard(int(n)); err != nil {
					return 0, 0
				}
			}
		default:
			// The trailer or anything else: no frame to read.
			return 0, 0
		}
	}
}

// quotaWebPSize reads the first chunk: the canvas of an extended file
// (VP8X), or the frame of a simple lossy (VP8) or lossless (VP8L) one.
func quotaWebPSize(r io.Reader) (int64, int64) {
	var head [30]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, 0
	}
	switch string(head[12:16]) {
	case "VP8X":
		w := uint32(head[24]) | uint32(head[25])<<8 | uint32(head[26])<<16
		h := uint32(head[27]) | uint32(head[28])<<8 | uint32(head[29])<<16
		return int64(w) + 1, int64(h) + 1
	case "VP8 ":
		if !bytes.Equal(head[23:26], []byte{0x9d, 0x01, 0x2a}) {
			return 0, 0
		}
		return int64(binary.LittleEndian.Uint16(head[26:28]) & 0x3fff), int64(binary.LittleEndian.Uint16(head[28:30]) & 0x3fff)
	case "VP8L":
		if head[20] != 0x2f {
			return 0, 0
		}
		bits := binary.LittleEndian.Uint32(head[21:25])
		return int64(bits&0x3fff) + 1, int64(bits>>14&0x3fff) + 1
	}
	return 0, 0
}

// quotaJPEGSize walks the marker segments up to the first scan and keeps
// the largest frame header (SOF) seen, so a second frame cannot hide a
// larger image behind a small one. Thumbnails live inside APP segments,
// which are skipped whole.
func quotaJPEGSize(r *bufio.Reader) (int64, int64) {
	if _, err := r.Discard(2); err != nil {
		return 0, 0
	}
	var w, h int64
	for {
		b, err := r.ReadByte()
		if err != nil || b != 0xff {
			return 0, 0
		}
		marker := byte(0xff)
		for marker == 0xff {
			if marker, err = r.ReadByte(); err != nil {
				return 0, 0
			}
		}
		if marker == 0x01 || marker >= 0xd0 && marker <= 0xd7 {
			continue
		}
		if marker == 0xd9 || marker == 0xda {
			// End of image or start of scan: the frame is known by now.
			return w, h
		}
		var length [2]byte
		if _, err := io.ReadFull(r, length[:]); err != nil {
			return 0, 0
		}
		n := int(binary.BigEndian.Uint16(length[:])) - 2
		if n < 0 {
			return 0, 0
		}
		if marker >= 0xc0 && marker <= 0xcf && marker != 0xc4 && marker != 0xc8 && marker != 0xcc {
			var frame [5]byte
			if n < len(frame) {
				return 0, 0
			}
			if _, err := io.ReadFull(r, frame[:]); err != nil {
				return 0, 0
			}
			fh, fw := int64(binary.BigEndian.Uint16(frame[1:3])), int64(binary.BigEndian.Uint16(frame[3:5]))
			if fh == 0 || fw == 0 {
				// A height defined later (DNL) is not known before the call.
				return 0, 0
			}
			w, h = max(w, fw), max(h, fh)
			n -= len(frame)
		}
		if _, err := r.Discard(n); err != nil {
			return 0, 0
		}
	}
}

// quotaImageRules are what a provider documents about the input tokens of
// an image on a connection, used as a floor under the rate's ceiling.
type quotaImageRules struct {
	// tokens is the provider's formula for an image of a given size; nil
	// when the provider publishes none.
	tokens func(w, h int64) int64
	// max is the documented maximum for one image, whatever its size; 0
	// when none is documented.
	max int64
	// urls says the provider documents that it fetches an image URL as an
	// image only, billed by the image rules (a URL to a video or a PDF is
	// refused, not billed by another rule).
	urls bool
}

// floor is the reservation floor of one image, false when it cannot be
// bounded: a URL the provider does not vouch for, unless the approved rate
// opts in (the store checks that), or an image of unknown size where the
// provider's formula depends on the size and no maximum is documented.
func (rules quotaImageRules) floor(img quotaImage) (floor int64, unvouchedURL, ok bool) {
	if img.url {
		return rules.max, !rules.urls, true
	}
	if rules.tokens == nil {
		// No published formula: the approved ceiling is the bound.
		return 0, false, true
	}
	if img.width == 0 {
		return rules.max, false, rules.max > 0
	}
	return max(rules.tokens(img.width, img.height), 0), false, true
}

func quotaCeilDiv(a, b int64) int64 { return (a + b - 1) / b }

// quotaAnthropicImageRules follow Claude's vision guide
// (https://platform.claude.com/docs/en/build-with-claude/vision, "Resolution
// and token cost"): an image costs ceil(width/28) x ceil(height/28) visual
// tokens, and larger images are downscaled to the model's tier, at most
// 4,784 visual tokens (the high-resolution tier; the standard tier stops at
// 1,568). Downscaling only removes patches, so the formula capped at 4,784
// bounds every model.
var quotaAnthropicImageRules = quotaImageRules{
	tokens: func(w, h int64) int64 { return min(quotaCeilDiv(w, 28)*quotaCeilDiv(h, 28), 4784) },
	max:    4784,
}

// quotaOpenAIImageFamily is one row of OpenAI's image cost tables
// (https://developers.openai.com/api/docs/guides/images-vision, "Calculating
// costs"). Patch-based models bill ceil(multiplier x patches), where patches
// are 32x32 squares and an image over 30,000 patches after resizing is
// rejected; tile-based models bill base + tile tokens per 512x512 tile after
// fitting the image in 2048x2048 and its shortest side in 768. Low detail
// costs no more than these: the base tokens, or a smaller patch budget.
type quotaOpenAIImageFamily struct {
	model string
	// multiplier is in hundredths, for patch-based models.
	multiplier int64
	base, tile int64
}

var quotaOpenAIImageFamilies = []quotaOpenAIImageFamily{
	{model: "gpt-6-astra", multiplier: 120},
	{model: "gpt-5.6-sol", multiplier: 120},
	{model: "gpt-5.6-terra", multiplier: 120},
	{model: "gpt-5.6-luna", multiplier: 120},
	{model: "gpt-5.5", multiplier: 120},
	{model: "gpt-5.4", multiplier: 120},
	{model: "gpt-5.4-mini", multiplier: 120},
	{model: "gpt-5.4-nano", multiplier: 120},
	{model: "gpt-5.2", multiplier: 120},
	{model: "gpt-5-mini", multiplier: 120},
	{model: "gpt-5-nano", multiplier: 150},
	{model: "gpt-4.1-mini", multiplier: 162},
	{model: "gpt-4.1-nano", multiplier: 246},
	{model: "o4-mini", multiplier: 172},
	{model: "gpt-5.1", base: 70, tile: 140},
	{model: "gpt-5", base: 70, tile: 140},
	{model: "gpt-4o", base: 85, tile: 170},
	{model: "gpt-4.1", base: 85, tile: 170},
	{model: "gpt-4o-mini", base: 2833, tile: 5667},
	{model: "o1", base: 75, tile: 150},
	{model: "o1-pro", base: 75, tile: 150},
	{model: "o3", base: 75, tile: 150},
}

// quotaOpenAIMaxPatches is the patch count above which OpenAI rejects an
// image instead of billing it.
const quotaOpenAIMaxPatches = 30000

func (f quotaOpenAIImageFamily) tokens(w, h int64) int64 {
	if f.multiplier > 0 {
		patches := min(quotaCeilDiv(w, 32)*quotaCeilDiv(h, 32), quotaOpenAIMaxPatches)
		return quotaCeilDiv(f.multiplier*patches, 100)
	}
	if long := max(w, h); long > 2048 {
		// Fit in 2048x2048, keeping the aspect ratio.
		w, h = w*2048/long, h*2048/long
	}
	if short := min(w, h); short > 768 {
		w, h = w*768/short, h*768/short
	}
	return f.base + f.tile*quotaCeilDiv(max(w, 1), 512)*quotaCeilDiv(max(h, 1), 512)
}

func (f quotaOpenAIImageFamily) max() int64 {
	if f.multiplier > 0 {
		return quotaCeilDiv(f.multiplier*quotaOpenAIMaxPatches, 100)
	}
	// 2048x768 after fitting: 4 x 2 tiles.
	return f.base + 8*f.tile
}

// quotaSnapshot matches a model to a documented name: the name itself or
// one of its dated snapshots (gpt-4o-2024-08-06).
var quotaSnapshot = lazyregexp.New(`^-\d{4}-\d{2}-\d{2}$`)

// quotaOpenAIImageRules picks the model's row; a model the tables do not
// name is bounded by every row at once, so a new model costs at most the
// dearest documented formula until it is documented.
func quotaOpenAIImageRules(model string) quotaImageRules {
	families := quotaOpenAIImageFamilies
	for _, f := range quotaOpenAIImageFamilies {
		if rest, ok := strings.CutPrefix(model, f.model); ok && (rest == "" || quotaSnapshot.MatchString(rest)) {
			families = []quotaOpenAIImageFamily{f}
			break
		}
	}
	rules := quotaImageRules{urls: true, tokens: func(w, h int64) int64 {
		var n int64
		for _, f := range families {
			n = max(n, f.tokens(w, h))
		}
		return n
	}}
	for _, f := range families {
		rules.max = max(rules.max, f.max())
	}
	return rules
}

// quotaGeminiImageRules follow the Gemini API: on Gemini 3 and later an
// image costs a fixed count set by its media resolution, at most 1,120 at
// the default and high levels (https://ai.google.dev/gemini-api/docs/media-resolution;
// the 2,240 ultra-high level is set per part, which the profile refuses).
// Earlier models bill 258 tokens for an image of at most 384x384 and 258 per
// tile above it (https://ai.google.dev/gemini-api/docs/tokens). The tile edge
// counted here is the shortest side over 1.5, kept between 256 and 768
// pixels: never larger than the documented 768-pixel tile, so it never counts
// fewer tiles. That formula grows with the image and has no documented
// maximum, so an image whose size cannot be read is refused.
func quotaGeminiImageRules(model string) quotaImageRules {
	fixed := quotaImageRules{tokens: func(int64, int64) int64 { return 1120 }, max: 1120}
	if quotaGeminiFixedImages.MatchString(model) {
		return fixed
	}
	tiled := func(w, h int64) int64 {
		if w <= 384 && h <= 384 {
			return 258
		}
		edge := min(max(min(w, h)*2/3, 256), 768)
		return 258 * quotaCeilDiv(w, edge) * quotaCeilDiv(h, edge)
	}
	if quotaGeminiTiledImages.MatchString(model) {
		return quotaImageRules{tokens: tiled}
	}
	return quotaImageRules{tokens: func(w, h int64) int64 { return max(tiled(w, h), 1120) }}
}

var (
	quotaGeminiFixedImages = lazyregexp.New(`^gemini-([3-9]|[1-9][0-9])(\.|-|$)`)
	quotaGeminiTiledImages = lazyregexp.New(`^gemini-(1\.|2\.|2-)`)
)

// quotaNovaImageRules: Amazon Nova 2 bills a flat 230 tokens per image
// (https://docs.aws.amazon.com/nova/latest/nova2-userguide/using-multimodal-models.html,
// "Image-token estimation"). Nova 1 publishes only approximate counts, so
// it has no formula here.
var quotaNovaImageRules = quotaImageRules{tokens: func(int64, int64) int64 { return 230 }, max: 230}

// quotaImageRulesFor is the documented image rule of a connection.
// Translating adapters take inline images only; URLs are vouched for only
// where the provider receives them in its own API: OpenAI's chat and
// Responses image inputs and Claude's URL image source.
func quotaImageRulesFor(p *config.Provider, model, capability string) quotaImageRules {
	switch p.Protocol {
	case "openai":
		switch {
		case sameCatalogBase(p.BaseURL, "https://api.openai.com/v1"):
			return quotaOpenAIImageRules(model)
		case sameCatalogBase(p.BaseURL, "https://api.anthropic.com/v1"):
			return quotaAnthropicImageRules
		case sameCatalogBase(p.BaseURL, "https://generativelanguage.googleapis.com/v1beta/openai"):
			return quotaGeminiImageRules(model)
		}
	case "anthropic":
		rules := quotaAnthropicImageRules
		rules.urls = capability == "messages" && (sameCatalogBase(p.BaseURL, "https://api.anthropic.com") || sameCatalogBase(p.BaseURL, "https://api.anthropic.com/v1"))
		return rules
	case "gemini":
		return quotaGeminiImageRules(model)
	case "bedrock":
		switch {
		case strings.Contains(model, "anthropic.claude"):
			return quotaAnthropicImageRules
		case strings.Contains(model, "amazon.nova-2-"):
			return quotaNovaImageRules
		}
	}
	return quotaImageRules{}
}

// imageFloors is the reservation floor of each image of the request and how
// many are URLs the provider does not vouch for; false when an image
// cannot be bounded.
func (e quotaEstimate) imageFloors(rules quotaImageRules) ([]int64, int64, bool) {
	floors := make([]int64, 0, len(e.imageList))
	var unvouched int64
	for _, img := range e.imageList {
		floor, url, ok := rules.floor(img)
		if !ok {
			return nil, 0, false
		}
		if url {
			unvouched++
		}
		floors = append(floors, floor)
	}
	return floors, unvouched, true
}
