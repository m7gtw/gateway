package gateway

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type closeCounter struct {
	io.Reader
	closed int
}

func (c *closeCounter) Close() error { c.closed++; return nil }

type resetAfter struct{ after []byte }

func (f *resetAfter) Read(p []byte) (int, error) {
	if len(f.after) == 0 {
		return 0, errors.New("connection reset")
	}
	n := copy(p, f.after)
	f.after = f.after[n:]
	return n, nil
}

// readTranslatorAnswer reads what io.ReadAll over the same bound reads,
// whatever the stated length, closes the body, and sizes its buffer once
// when the length is stated.
func TestReadTranslatorAnswerMatchesReadAll(t *testing.T) {
	answer := strings.Repeat("abcdefgh", 1<<13)
	for _, tc := range []struct {
		name   string
		body   string
		length int64
	}{
		{"stated", answer, int64(len(answer))},
		{"unknown", answer, -1},
		{"stated short", answer, 100},
		{"stated long", answer[:100], int64(len(answer))},
		{"empty", "", 0},
		{"past the bound", strings.Repeat("x", translatorAnswerLimit+10), translatorAnswerLimit + 10},
	} {
		want, _ := io.ReadAll(io.LimitReader(strings.NewReader(tc.body), translatorAnswerLimit))
		body := &closeCounter{Reader: strings.NewReader(tc.body)}
		got, err := readTranslatorAnswer(&http.Response{Body: body, ContentLength: tc.length})
		if err != nil || !bytes.Equal(got, want) || body.closed != 1 {
			t.Fatalf("%s: %d bytes (want %d), err %v, closed %d", tc.name, len(got), len(want), err, body.closed)
		}
		if tc.name == "stated" && cap(got) != len(answer)+1 {
			t.Fatalf("a stated length of %d gave a buffer of %d", len(answer), cap(got))
		}
	}
	// A read error is returned, as io.ReadAll returns it.
	body := &closeCounter{Reader: &resetAfter{after: []byte("partial")}}
	got, err := readTranslatorAnswer(&http.Response{Body: body, ContentLength: 50})
	if err == nil || string(got) != "partial" || body.closed != 1 {
		t.Fatalf("%q, %v, closed %d", got, err, body.closed)
	}
}
