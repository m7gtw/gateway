package loggingcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailureOwnershipCounterexamples(t *testing.T) {
	for name, body := range map[string]string{
		"literal":                  `problem(w,503,"unavailable","unavailable")`,
		"raw header":               `w.WriteHeader(502)`,
		"managed JSON":             `writeManagedJSON(w,500,body)`,
		"shared managed JSON":      `corekit.WriteManagedJSON(w,status,body)`,
		"SCIM failure":             `scimError(w,500,"failed","failed")`,
		"upstream writer":          `writeUpstreamProblem(w,ctx,err)`,
		"http alias":               `stdhttp.Error(w,"failed",stdhttp.StatusInternalServerError)`,
		"dynamic":                  `problem(w,status,"failed","failed")`,
		"empty annotation":         "// gateway:problem-policy\nproblem(w,503,\"busy\",\"busy\")",
		"unknown annotation":       "// gateway:problem-skip skip this\nproblem(w,503,\"failed\",\"failed\")",
		"stale annotation":         "// gateway:problem-logged previous owner\nother()\nproblem(w,503,\"failed\",\"failed\")",
		"client cannot waive 5xx":  "// gateway:problem-client bounded client\nproblem(w,503,\"failed\",\"failed\")",
		"parenthesized hex":        "// gateway:problem-client bounded client\nproblem(w,(0x1f4),\"failed\",\"failed\")",
		"arithmetic":               "// gateway:problem-client bounded client\nproblem(w,400+100,\"failed\",\"failed\")",
		"conversion":               "// gateway:problem-client bounded client\nproblem(w,int(500),\"failed\",\"failed\")",
		"nonlocal log":             `if flag { s.log.ErrorContext(ctx,"failed","error",err) }; problem(w,503,"failed","failed")`,
		"SCIM nil cause":           `s.scimFailure(w,r,503,"failed",nil)`,
		"nil cause":                `s.fail(w,r,503,"failed","failed",nil)`,
		"wrapped nil":              `s.fail(w,r,503,"failed","failed",(nil))`,
		"converted nil":            `s.fail(w,r,503,"failed","failed",error(nil))`,
		"variadic cannot hide nil": `s.failAs(w,r,"event",503,"failed","failed",nil,attr)`,
		"invalid status":           `problem(w,-1,"failed","failed")`,
	} {
		t.Run(name, func(t *testing.T) {
			findings, err := Source("fixture.go", []byte("package gateway\nimport stdhttp \"net/http\"\nfunc (s *Server) route(){\n"+body+"\n}"))
			if err != nil || len(findings) == 0 {
				t.Fatal("silent failure escaped the gate", findings, err)
			}
		})
	}
	for _, status := range []string{"StatusHTTPVersionNotSupported", "StatusVariantAlsoNegotiates", "StatusInsufficientStorage", "StatusLoopDetected", "StatusNotExtended", "StatusNetworkAuthenticationRequired"} {
		findings, err := Source("fixture.go", []byte("package gateway\nimport stdhttp \"net/http\"\nfunc f(){\n// gateway:problem-client bounded client\nproblem(w,stdhttp."+status+",\"failed\",\"failed\")\n}"))
		if err != nil || len(findings) != 1 {
			t.Fatal("standard server status escaped", status, findings, err)
		}
	}
}

func TestReviewedOwnershipAndClientCases(t *testing.T) {
	source := `package gateway
import "net/http"
func (s *Server) route(){
 problem(w,400,"bad","bad")
 problem(w,http.StatusNotFound,"missing","missing")
 s.fail(w,r,503,"failed","failed",err)
 s.failAs(w,r,"event",503,"failed","failed",err,attr)
 // gateway:problem-policy explicit admission limit
 problem(w,503,"busy","busy")
 // gateway:problem-logged upstreamFailed owns sanitized cause
 w.WriteHeader(status)
 // gateway:problem-client validated bounded client mapping
 problem(w,status,"bad","bad")
 // gateway:problem-logged logAttemptFailure owns sanitized cause
 writeUpstreamProblem(w,ctx,err)
}
func (m *messagesStream) failExample(){m.fail("message","kind")}
`
	findings, err := Source("fixture.go", []byte(source))
	if err != nil || len(findings) != 0 {
		t.Fatal(findings, err)
	}
	if _, err := Source("invalid.go", []byte("not go")); err == nil {
		t.Fatal("invalid source silently passed")
	}
}

func TestTreeIsBoundedAndDeterministic(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"internal/gateway", "cmd/gateway"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, source := range map[string]string{
		"internal/gateway/b.go":         "package gateway; func b(){problem(w,503,\"failed\",\"private detail\")}",
		"internal/gateway/a.go":         "package gateway; func a(){w.WriteHeader(500)}",
		"internal/gateway/skip_test.go": "not valid go; ignored test fixture",
		"cmd/gateway/main.go":           "package main; func main(){}",
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	first, err := Tree(root)
	if err != nil || len(first) != 2 || first[0].File != "internal/gateway/a.go" {
		t.Fatal(first, err)
	}
	second, err := Tree(root)
	if err != nil || len(second) != len(first) {
		t.Fatal(second, err)
	}
	for i := range first {
		if first[i] != second[i] || strings.Contains(first[i].String(), "private detail") {
			t.Fatal("unstable or payload-bearing diagnostic")
		}
	}
}
