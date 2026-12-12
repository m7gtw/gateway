package privacy

import (
	"github.com/dlclark/regexp2"
	"testing"
	"time"
)

func TestCompoundWordAndWhitespaceClasses(t *testing.T) {
	for _, tc := range []struct {
		pattern, text string
		want          bool
	}{
		{`^[\W_]$`, "\u0301", true}, {`^[\W_]$`, "Ⅻ", false}, {`^[\W_]$`, "_", true}, {`^[\W_]$`, "😀", true},
		{`^[^\W_]$`, "Ⅻ", true}, {`^[^\W_]$`, "_", false}, {`^[^\W_]$`, "²", true},
		{`^[\S_]$`, "\x1e", false}, {`^[\S_]$`, "𝟜", true}, {`^[]\W]$`, "]", true}, {`^[]\W]$`, "Ⅻ", false},
	} {
		rx, err := Compile(tc.pattern, regexp2.None, time.Second)
		if err != nil {
			t.Fatal(tc.pattern, err)
		}
		yes, err := Match(rx, tc.text)
		if err != nil || yes != tc.want {
			t.Fatalf("%q matched %q = %v, err %v", tc.pattern, tc.text, yes, err)
		}
	}
}

func TestPrivatePoliciesCannotRequestDebugOutput(t *testing.T) {
	for _, p := range []string{"(?d)x", "(?iD:x)", "(?ims-d:x)", "(?# [)(?d)x", "(?x)# [\n(?d)x", `[(?d)]`} {
		if _, err := pythonPattern(p); err == nil {
			t.Fatal("unexpected diagnostic option")
		}
	}
	if _, err := Compile("x", regexp2.Debug, time.Second); err == nil {
		t.Fatal("debug mode enabled")
	}
	for _, p := range []string{`\(\?d\)`, `(?P<d>value)`} {
		if _, err := pythonPattern(p); err != nil {
			t.Fatal(err)
		}
	}
}
