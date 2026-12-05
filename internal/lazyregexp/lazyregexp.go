// Package lazyregexp is a regexp.Regexp compiled on first use.
//
// The gateway declares a few hundred package-level validation patterns, most
// for features that are off in a given deployment, and many use counted
// repetitions ({0,255}) whose compiled programs take 25-110 KB each. Compiled
// at package init they held about 5 MB of live heap from the first instant,
// which the collector's pacing then multiplies into peak memory. A
// pattern declared with New costs a few words until a caller matches it.
//
// Patterns are compile-time constants, so a bad one is a programming error:
// under `go test` every New compiles at once (as the standard library's own
// internal lazy regexp does), so a malformed pattern fails the package's test
// binary at init instead of waiting for a request to reach it.
package lazyregexp

import (
	"os"
	"regexp"
	"strings"
	"sync"
)

// Regexp is safe for concurrent use: the first caller compiles under a
// sync.Once and every caller then shares the same *regexp.Regexp.
type Regexp struct {
	str  string
	once sync.Once
	rx   *regexp.Regexp
}

// New declares a pattern compiled with regexp.MustCompile on first use.
func New(str string) *Regexp {
	r := deferred(str)
	if inTest {
		r.re()
	}
	return r
}

func deferred(str string) *Regexp { return &Regexp{str: str} }

var inTest = len(os.Args) > 0 && strings.HasSuffix(strings.TrimSuffix(os.Args[0], ".exe"), ".test")

func (r *Regexp) re() *regexp.Regexp {
	r.once.Do(r.build)
	return r.rx
}

func (r *Regexp) build() { r.rx = regexp.MustCompile(r.str) }

// Regexp returns the compiled expression, compiling it if needed.
func (r *Regexp) Regexp() *regexp.Regexp { return r.re() }

// String returns the source text without compiling it.
func (r *Regexp) String() string { return r.str }

func (r *Regexp) FindAll(b []byte, n int) [][]byte { return r.re().FindAll(b, n) }
func (r *Regexp) FindAllStringSubmatch(s string, n int) [][]string {
	return r.re().FindAllStringSubmatch(s, n)
}
func (r *Regexp) FindAllSubmatch(b []byte, n int) [][][]byte { return r.re().FindAllSubmatch(b, n) }
func (r *Regexp) FindStringSubmatch(s string) []string       { return r.re().FindStringSubmatch(s) }
func (r *Regexp) Match(b []byte) bool                        { return r.re().Match(b) }
func (r *Regexp) MatchString(s string) bool                  { return r.re().MatchString(s) }
func (r *Regexp) ReplaceAll(src, repl []byte) []byte         { return r.re().ReplaceAll(src, repl) }
func (r *Regexp) ReplaceAllString(src, repl string) string   { return r.re().ReplaceAllString(src, repl) }
func (r *Regexp) ReplaceAllStringFunc(src string, repl func(string) string) string {
	return r.re().ReplaceAllStringFunc(src, repl)
}
