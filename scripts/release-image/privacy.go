package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var hostPattern = regexp.MustCompile(`^[a-z0-9.-]+$`)
var repoPattern = regexp.MustCompile(`^[a-z0-9._-]+/[a-z0-9._/-]+$`)

func anonymousClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
}
func refusal(status int) bool { return status == 401 || status == 403 || status == 404 }
func private(registry, repository string, client *http.Client) (int, error) {
	if !hostPattern.MatchString(registry) || !repoPattern.MatchString(repository) {
		return 0, errors.New("invalid registry or repository name")
	}
	for _, part := range strings.Split(repository, "/") {
		if part == "" || part == "." || part == ".." {
			return 0, errors.New("invalid repository path")
		}
	}
	endpoint := url.URL{Scheme: "https", Host: registry, Path: "/token", RawQuery: url.Values{"service": {registry}, "scope": {"repository:" + repository + ":pull"}}.Encode()}
	response, err := client.Get(endpoint.String())
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	var token string
	if response.StatusCode == http.StatusOK {
		const maxToken = 65536
		b, err := io.ReadAll(io.LimitReader(response.Body, maxToken+1))
		if err != nil {
			return 0, err
		}
		var obj map[string]json.RawMessage
		if len(b) > maxToken || json.Unmarshal(b, &obj) != nil || json.Unmarshal(obj["token"], &token) != nil || token == "" {
			return 0, errors.New("invalid anonymous token response")
		}
	} else if !refusal(response.StatusCode) {
		return 0, fmt.Errorf("unexpected token service status %d; privacy not proven", response.StatusCode)
	}
	endpoint.Path = "/v2/" + repository + "/tags/list"
	endpoint.RawQuery = ""
	req, err := http.NewRequest(http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return 0, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	listing, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer listing.Body.Close()
	if listing.StatusCode == 200 {
		return 0, fmt.Errorf("%s/%s can be listed without credentials: the package is public", registry, repository)
	}
	if !refusal(listing.StatusCode) {
		return 0, fmt.Errorf("unexpected anonymous status %d; privacy not proven", listing.StatusCode)
	}
	return listing.StatusCode, nil
}
