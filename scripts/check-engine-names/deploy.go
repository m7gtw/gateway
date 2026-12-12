package main

import (
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var templateComment = regexp.MustCompile(`(?s)\{\{-?[[:space:]\pZ]*/\*.*?\*/[[:space:]\pZ]*-?\}\}`)
var hashComment = regexp.MustCompile(`(?m)(^|[[:space:]\pZ])#.*$`)
var slashComment = regexp.MustCompile(`(?m)(^|[[:space:]\pZ])//.*$`)
var deployEnv = regexp.MustCompile(`\bGATEWAY_[A-Z0-9_]+`)
var profiles = regexp.MustCompile(`\bprofiles:[[:space:]\pZ]*\[([^\]]*)\]`)
var envSetting = regexp.MustCompile(`(?m)^[[:space:]\pZ]*[a-z_]+_env:[[:space:]\pZ]*["']?([A-Za-z_][A-Za-z0-9_]*)`)

func (c *checker) deployFile(file string) error {
	b, err := c.text(file)
	if err != nil {
		return err
	}
	text := templateComment.ReplaceAllString(string(b), "")
	comments := hashComment
	if path.Ext(file) == ".mjs" {
		comments = slashComment
	}
	text = comments.ReplaceAllString(text, "$1")
	for _, s := range deployEnv.FindAllString(text, -1) {
		if !strings.HasPrefix(s, "GATEWAY_TEST_") {
			c.add("deploy", s, file)
		}
	}
	for _, m := range profiles.FindAllStringSubmatch(text, -1) {
		for _, s := range strings.FieldsFunc(m[1], func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
			c.add("deploy", "profile "+strings.Trim(s, "'\""), file)
		}
	}
	for _, m := range envSetting.FindAllStringSubmatch(text, -1) {
		c.add("deploy", m[1], file)
	}
	return nil
}
func (c *checker) deploy() error {
	for _, top := range []string{"deploy", "config"} {
		err := c.walk(top, func(file string, d fs.DirEntry) error {
			if d.IsDir() {
				if strings.HasSuffix(d.Name(), "-evidence") || top == "config" && file != top {
					return fs.SkipDir
				}
				return nil
			}
			ext := path.Ext(file)
			if top == "config" && ext != ".yaml" {
				return nil
			}
			if !slices.Contains([]string{".yaml", ".yml", ".tpl", ".json", ".mjs", ".py", ".sh", ".tf", ".ps1"}, ext) {
				return nil
			}
			return c.deployFile(file)
		})
		if err != nil {
			return err
		}
	}
	return nil
}
