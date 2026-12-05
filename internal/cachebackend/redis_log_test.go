package cachebackend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestRedisClientMessagesGoToSlogWithoutEndpoint(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	defer slog.SetDefault(previous)

	dial := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 6379},
		Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
	redisLogger{}.Printf(context.Background(), "redis: connection pool: failed to dial after %d attempts: %v", 5, dial)
	redisLogger{}.Printf(nil, "redis: %s rejected %s", "rediss://user:hunter2@cache.internal:6380", "cache.internal")

	out := buf.String()
	// The leak is looked for in what the logger wrote, field by field,
	// never in the record's own timestamp: a bare port number such as
	// 6380 also appears in the microseconds of a time (…13:53:26.663808),
	// which failed this test about once in a thousand runs.
	written := ""
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line is not JSON: %v: %s", err, line)
		}
		delete(record, "time")
		fields, _ := json.Marshal(record)
		written += string(fields) + "\n"
	}
	for _, leak := range []string{"10.1.2.3", "6379", "hunter2", "cache.internal", "6380"} {
		if strings.Contains(written, leak) {
			t.Fatalf("log leaked %q: %s", leak, out)
		}
	}
	for _, want := range []string{`"level":"WARN"`, `"msg":"cache_client_message"`, `"backend":"redis"`, "after 5 attempts", "connect: connection refused", "[omitted]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log missing %q: %s", want, out)
		}
	}
}

func TestRedisLogDetailEdgeCases(t *testing.T) {
	cases := []struct {
		format string
		args   []any
		want   string
	}{
		{"no args", nil, "no args"},
		{"conn[%d] ok=%v", []any{42, true}, "conn[42] ok=true"},
		{"err=%v", []any{errors.New("dial tcp 1.2.3.4:6379: boom")}, "err=*errors.errorString"},
		{"err=%v", []any{context.DeadlineExceeded}, "err=timeout"},
		{"raw=%s", []any{[]byte("secret")}, "raw=[omitted]"},
		{"addr=%v", []any{&net.TCPAddr{IP: net.ParseIP("1.2.3.4"), Port: 1}}, "addr=[omitted]"},
	}
	for _, c := range cases {
		if got := redisLogDetail(c.format, c.args); got != c.want {
			t.Errorf("redisLogDetail(%q) = %q, want %q", c.format, got, c.want)
		}
	}
}
