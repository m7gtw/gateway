package gateway

import (
	"bytes"
	"strings"
	"testing"
)

// A masked prompt is written into the multipart body in place: the
// boundary, every header and every other part keep their bytes. A body the
// splice cannot prove faithful is refused instead of re-encoded.
func TestSpliceFormFieldKeepsEveryOtherByte(t *testing.T) {
	const boundary = "b0und'ary(1)"
	head := "preamble\r\n--" + boundary + "\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\npublic\r\n" +
		"--" + boundary + "\r\ncontent-disposition: form-data; name=\"image\"; filename=\"a.png\"\r\nContent-Type: image/png\r\n\r\n\x89PNG\r\n\x00--not-the-boundary\r\n"
	prompt := "--" + boundary + "\r\nContent-Disposition: form-data; name=\"prompt\"\r\n\r\nmail bob@example.com\r\n"
	tail := "--" + boundary + "--\r\nepilogue"
	out, ok := spliceFormField([]byte(head+prompt+tail), boundary, "prompt", "mail [REDACTED:email]")
	want := head + strings.Replace(prompt, "bob@example.com", "[REDACTED:email]", 1) + tail
	if !ok || !bytes.Equal(out, []byte(want)) {
		t.Fatalf("splice: %v\n%q\nwant\n%q", ok, out, want)
	}
	for name, body := range map[string]string{
		"lf lines":        strings.ReplaceAll(head+prompt+tail, "\r\n", "\n"),
		"prompt twice":    head + prompt + prompt + tail,
		"no prompt":       head + tail,
		"unclosed prompt": head + prompt,
	} {
		if _, ok := spliceFormField([]byte(body), boundary, "prompt", "x"); ok {
			t.Errorf("%s: spliced", name)
		}
	}
}
