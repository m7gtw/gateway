package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(body string, size int64) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), ContentLength: size}
}
func TestPinnedRefresh(t *testing.T) {
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	sha := strings.Repeat("a", 40)
	invalid := false
	seen := 0
	client := &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" || req.URL.Host != "raw.githubusercontent.com" || !strings.HasPrefix(req.URL.Path, "/openai/codex/"+sha+"/") {
			return nil, errors.New("unexpected origin or revision")
		}
		seen++
		body := req.URL.Path
		if strings.HasSuffix(body, "models.json") {
			body = `{"models":[{"slug":"example"}]}`
			if invalid {
				body = `{"models":[{}]}`
			}
		}
		return response(body, int64(len(body))), nil
	})}
	err = refresh(t.Context(), r, client, "rust-v1.2.3", sha)
	if err != nil || seen != 4 {
		t.Fatalf("refresh: %d requests, %v", seen, err)
	}
	before, err := verify(r)
	if err != nil || before.Commit != sha {
		t.Fatalf("verify: %v, %v", before, err)
	}
	invalid = true
	if err = refresh(t.Context(), r, client, "rust-v1.2.4", sha); err == nil {
		t.Fatal("accepted missing slug")
	}
	after, err := verify(r)
	if err != nil || after.Tag != before.Tag {
		t.Fatalf("previous release damaged: %v", err)
	}
	if err = r.WriteFile("NOTICE", []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = verify(r); err == nil {
		t.Fatal("accepted modified notice")
	}
}
func TestResponseLength(t *testing.T) {
	for _, tc := range []struct {
		name  string
		size  int64
		tries int
	}{{"short", 2, 3}, {"unknown", -1, 3}, {"too large", maxBytes + 1, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) { calls++; return response("x", tc.size), nil })}
			if _, err := download(context.Background(), c, "https://raw.githubusercontent.com/"); err == nil || calls != tc.tries {
				t.Fatalf("%d requests: %v", calls, err)
			}
		})
	}
}
func TestInstallRollsBack(t *testing.T) {
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err = r.WriteFile("models.json", []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = r.Mkdir("LICENSE", 0700); err != nil {
		t.Fatal(err)
	}
	if err = install(r, map[string][]byte{"models.json": []byte("replacement")}); err == nil {
		t.Fatal("overwrote directory")
	}
	data, err := r.ReadFile("models.json")
	if err != nil || string(data) != "original" {
		t.Fatalf("lost original: %q, %v", data, err)
	}
	if _, err = r.Stat("prompt.md"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("left partial refresh: %v", err)
	}
}
