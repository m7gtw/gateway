package gateway

import (
	"strings"
	"testing"
)

// An Images answer with b64_json images is far past the 64 KiB
// capture prefix (a 1K Seedream image is about 280 KiB): the images are
// counted as the answer streams, whatever the write boundaries are.
func TestImageCounterAcrossWrites(t *testing.T) {
	big := strings.Repeat("A", 300<<10)
	answers := map[string]int{
		`{"data":[{"b64_json":"` + big + `"},{"b64_json":"` + big + `"}],"usage":{"generated_images":2}}`: 2,
		`{"data":[{"url":"https://x/a.jpeg","revised_prompt":"a \"url\": \"y\" inside"}]}`:                1,
		"{\n  \"data\": [\n    {\n      \"b64_json\" :  \"" + big + "\"\n    }\n  ]\n}":                   1,
		`{"data":[{"b64_json":""},{"url":""},{"error":{"code":"OutputImageSensitiveContentDetected"}}]}`:  0,
		`{"data":[{"b64_json":"aW1n"},{"error":{"message":"refused"}},{"b64_json":"aW1n"}]}`:              2,
	}
	for answer, want := range answers {
		for _, size := range []int{1, 2, 3, 7, 17, 64, 4096, len(answer)} {
			c := &imageCounter{}
			for i := 0; i < len(answer); i += size {
				end := i + size
				if end > len(answer) {
					end = len(answer)
				}
				c.write([]byte(answer[i:end]))
			}
			if c.n != want {
				t.Fatalf("writes of %d bytes counted %d images, want %d, in %.80q", size, c.n, want, answer)
			}
		}
	}
}

func TestMediaUnitsOfALargeImagesAnswer(t *testing.T) {
	state := &usageState{operation: "images"}
	capture := newUsageCapture(state)
	answer := `{"data":[{"b64_json":"` + strings.Repeat("Q", 280<<10) + `"}],"usage":{"generated_images":1,"output_tokens":3888}}`
	for i := 0; i < len(answer); i += 32 << 10 {
		end := min(i+32<<10, len(answer))
		capture.Write([]byte(answer[i:end]))
	}
	// The capture's skeleton cuts the image, so the answer is parsed.
	if capture.truncated || len(capture.body) > 4096 {
		t.Fatalf("the image was kept: %d bytes", len(capture.body))
	}
	if units := capture.mediaUnits("images"); units == nil || *units != "1" {
		t.Fatalf("a large b64_json answer is not counted: %v", units)
	}
	// An answer whose skeleton still passes the bound is counted from the
	// stream.
	capture.truncated, capture.body = true, capture.body[:20]
	if units := capture.mediaUnits("images"); units == nil || *units != "1" {
		t.Fatalf("a cut answer is not counted from the stream: %v", units)
	}
	small := newUsageCapture(&usageState{operation: "images"})
	small.Write([]byte(`{"data":[{"url":"https://x/a.jpeg"}]}`))
	if units := small.mediaUnits("images"); units == nil || *units != "1" {
		t.Fatalf("a small answer is parsed as before: %v", units)
	}
	// Other operations keep no counter.
	if c := newUsageCapture(&usageState{operation: "chat"}); c.images != nil {
		t.Fatal("a chat answer is scanned for images")
	}
}

// A streamed Seedream generation is priced by the count of its
// completed event, read across any write boundary; an event stream without
// that count stays unpriced, never counted from its partial images.
func TestImageCounterOfAStreamedGeneration(t *testing.T) {
	big := strings.Repeat("A", 90<<10)
	streams := map[string]string{
		"event: image_generation.partial_succeeded\ndata: {\"type\":\"image_generation.partial_succeeded\",\"image_index\":0,\"b64_json\":\"" + big + "\"}\n\n" +
			"event: image_generation.partial_succeeded\ndata: {\"type\":\"image_generation.partial_succeeded\",\"image_index\":1,\"url\":\"https://x/b.jpeg\"}\n\n" +
			"event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"usage\":{\"generated_images\":2,\"output_tokens\":8192}}\n\ndata: [DONE]\n\n": "2",
		"event: image_generation.partial_image\ndata: {\"type\":\"image_generation.partial_image\",\"b64_json\":\"aW1n\"}\n\n" +
			"event: image_generation.partial_image\ndata: {\"type\":\"image_generation.partial_image\",\"b64_json\":\"aW1n\"}\n\n": "",
		"event: image_generation.completed\ndata: {\"usage\":{\"generated_images\":0}}\n\n": "",
	}
	for stream, want := range streams {
		for _, size := range []int{1, 5, 23, 4096, len(stream)} {
			capture := newUsageCapture(&usageState{operation: "images"})
			for i := 0; i < len(stream); i += size {
				end := min(i+size, len(stream))
				if _, err := capture.Write([]byte(stream[i:end])); err != nil {
					t.Fatal(err)
				}
			}
			got := ""
			if units := capture.mediaUnits("images"); units != nil {
				got = *units
			}
			if got != want {
				t.Fatalf("writes of %d bytes priced %q images, want %q, in %.80q", size, got, want, stream)
			}
		}
	}
}
