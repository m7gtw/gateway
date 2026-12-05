package cachebackend

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// A compromised cache can advertise an item larger than the operator's budget.
// Reject its frame before allocating the advertised body, not after decryption.
func TestReviewMemcachedRejectsOversizedFrameBeforeAllocation(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || (fields[0] != "get" && fields[0] != "gets") {
			return
		}
		// No body is sent: merely trusting this length must not allocate 16 MiB.
		_, _ = fmt.Fprintf(conn, "VALUE %s 0 %d 1\r\n", fields[1], 16<<20)
	}()
	t.Setenv("REVIEW_CACHE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	b, err := New(config.CacheBackendConfig{Backend: "memcached", Namespace: "bounded_review", KeyEnv: "REVIEW_CACHE_KEY",
		Addresses: []string{listener.Addr().String()}, Timeout: "250ms", AllowInsecure: true, MaxResponseBytes: 256})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, hit, _ := b.Get(context.Background(), "synthetic-token", sha256.Sum256([]byte("synthetic-input")))
	runtime.ReadMemStats(&after)
	<-done
	if hit {
		t.Fatal("untrusted oversized frame became a cache hit")
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
		t.Fatalf("oversized cache frame allocated %d bytes before rejection; 256-byte body policy must bound pre-decode work", allocated)
	}
}

func TestReviewMemcachedValidPayloadContainingProtocolText(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	want := []byte("prefix\r\nVALUE not-a-header 0 99999999 1\r\nEND\r\nsuffix")
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return
		}
		response := fmt.Sprintf("VALUE %s 0 %d 1\r\n%s\r\nEND\r\n", fields[1], len(want), want)
		for offset := 0; offset < len(response); {
			end := offset + 7
			if end > len(response) {
				end = len(response)
			}
			if _, err := io.WriteString(conn, response[offset:end]); err != nil {
				return
			}
			offset = end
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	transport, err := newMemcached(ctx, config.CacheBackendConfig{Backend: "memcached", Addresses: []string{listener.Addr().String()}, Timeout: "500ms", MaxResponseBytes: 256})
	if err != nil {
		t.Fatal(err)
	}
	defer transport.close()
	got, err := transport.get(ctx, "synthetic-bounded-payload")
	<-done
	if err != nil || string(got) != string(want) {
		t.Fatalf("valid bounded payload was mistaken for a protocol header: %v", err)
	}
}

func TestReviewRedisRejectsOversizedFrameBeforeAllocation(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		r := bufio.NewReader(conn)
		for {
			command, err := reviewReadRESPCommand(r)
			if err != nil || len(command) == 0 {
				return
			}
			switch strings.ToUpper(command[0]) {
			case "HELLO":
				_, _ = io.WriteString(conn, "-ERR unknown command 'HELLO'\r\n")
			case "GET", "GETRANGE":
				// GETRANGE alone cannot trust a malicious server's bulk length.
				_, _ = io.WriteString(conn, "$16777216\r\n")
				return
			default:
				_, _ = io.WriteString(conn, "+OK\r\n")
			}
		}
	}()
	t.Setenv("REVIEW_REDIS_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("REVIEW_REDIS_URL", "redis://"+listener.Addr().String()+"/0")
	b, err := New(config.CacheBackendConfig{Backend: "redis", Namespace: "bounded_review", KeyEnv: "REVIEW_REDIS_KEY", URLEnv: "REVIEW_REDIS_URL",
		Timeout: "500ms", AllowInsecure: true, MaxResponseBytes: 256})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, hit, _ := b.Get(context.Background(), "synthetic-token", sha256.Sum256([]byte("synthetic-input")))
	runtime.ReadMemStats(&after)
	<-done
	if hit {
		t.Fatal("untrusted oversized Redis frame became a hit")
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
		t.Fatalf("oversized Redis frame allocated %d bytes before rejection", allocated)
	}
}

func reviewReadRESPCommand(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "*") {
		return nil, io.ErrUnexpectedEOF
	}
	n, err := strconv.Atoi(strings.TrimSpace(line[1:]))
	if err != nil || n < 1 || n > 16 {
		return nil, io.ErrUnexpectedEOF
	}
	command := make([]string, n)
	for index := range command {
		line, err = r.ReadString('\n')
		if err != nil || !strings.HasPrefix(line, "$") {
			return nil, io.ErrUnexpectedEOF
		}
		size, err := strconv.Atoi(strings.TrimSpace(line[1:]))
		if err != nil || size < 0 || size > 16<<10 {
			return nil, io.ErrUnexpectedEOF
		}
		value := make([]byte, size+2)
		if _, err = io.ReadFull(r, value); err != nil {
			return nil, err
		}
		command[index] = string(value[:size])
	}
	return command, nil
}
