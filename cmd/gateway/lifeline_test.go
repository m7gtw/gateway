//go:build unix

package main

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The parent lifeline: its end is one stop, delivered once; what a
// launcher writes is ignored; and a value that names no inherited pipe or
// socket is refused at boot instead of leaving the gateway unprotected.
func TestParentLifelineEOFDeliversOneStop(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stops := make(chan os.Signal, 4)
	var logged bytes.Buffer
	done := make(chan struct{})
	go func() {
		watchParentLifeline(reader, stops, slog.New(slog.NewJSONHandler(&logged, nil)))
		close(done)
	}()
	if _, err := writer.Write([]byte("ignored")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-stops:
		t.Fatalf("a write is not the end of the lifeline: %v", got)
	case <-time.After(50 * time.Millisecond):
	}
	_ = writer.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher did not see the end of the lifeline")
	}
	if len(stops) != 1 {
		t.Fatalf("stops=%d, want exactly one", len(stops))
	}
	if got := <-stops; got != (parentLifelineClosed{}) || got.String() != "parent lifeline closed" {
		t.Fatalf("stop=%v", got)
	}
	if !strings.Contains(logged.String(), "gateway parent launcher gone") {
		t.Fatalf("log=%s", logged.String())
	}
}

func TestParentLifelineNeverBlocksAFullChannel(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	done := make(chan struct{})
	go func() {
		watchParentLifeline(reader, make(chan os.Signal), slog.New(slog.NewJSONHandler(io.Discard, nil)))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher blocked on a channel nobody reads")
	}
}

// After the first stop, a closed lifeline (the launcher killed during the
// drain) neither forces the exit nor counts as a repeat.
func TestClosedLifelineDuringTheDrainChangesNothing(t *testing.T) {
	stops := make(chan os.Signal, 1)
	stops <- parentLifelineClosed{}
	close(stops)
	exit := -1
	first := time.Unix(1_700_000_000, 0)
	watchStopSignals(stops, nil, first, func() time.Time { return first.Add(time.Hour) }, slog.New(slog.NewJSONHandler(io.Discard, nil)), slog.New(slog.NewJSONHandler(io.Discard, nil)), func(code int) { exit = code })
	if exit != -1 {
		t.Fatalf("a closed lifeline forced the exit with %d", exit)
	}
}

func TestASignalAfterALifelineDrainStartsTheWindow(t *testing.T) {
	first := time.Unix(1_700_000_000, 0)
	// A cleanup SIGTERM 5 s after the launcher was SIGKILLed is ignored and
	// starts the window; a repeat within it is ignored too; only a later one,
	// a deliberate second stop, forces the exit.
	stops := make(chan os.Signal, 3)
	stops <- syscall.SIGTERM
	stops <- syscall.SIGTERM
	stops <- syscall.SIGTERM
	close(stops)
	times := []time.Time{first.Add(5 * time.Second), first.Add(5500 * time.Millisecond), first.Add(7 * time.Second)}
	calls := 0
	now := func() time.Time { calls++; return times[calls-1] }
	exit := -1
	quiet := slog.New(slog.NewJSONHandler(io.Discard, nil))
	watchStopSignals(stops, parentLifelineClosed{}, first, now, quiet, quiet, func(code int) { exit = code })
	if exit != 143 || calls != 3 {
		t.Fatalf("exit %d after %d signals, want 143 on the third", exit, calls)
	}
}

func TestParentLifelineValueIsCheckedAtBoot(t *testing.T) {
	if file, err := openParentLifeline(""); file != nil || err != nil {
		t.Fatalf("unset: %v %v", file, err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	// A duplicate, so the wrapped descriptor has one owner that closes it.
	duplicate, err := syscall.Dup(int(reader.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	file, err := openParentLifeline(strconv.Itoa(duplicate))
	if err != nil || file == nil {
		t.Fatalf("an open pipe was refused: %v", err)
	}
	_ = file.Close()
	// A connected socket pair is what the NPX launcher's libuv hands over.
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(pair[1]) }()
	file, err = openParentLifeline(strconv.Itoa(pair[0]))
	if err != nil || file == nil {
		t.Fatalf("a connected socket was refused: %v", err)
	}
	_ = file.Close()
	// An unconnected socket would fail the first read and drain at boot.
	listening, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(listening) }()
	regular, err := os.CreateTemp(t.TempDir(), "lifeline")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = regular.Close() }()
	for value, want := range map[string]string{
		"three":                         "must be the number of an inherited descriptor",
		"2":                             "must be the number of an inherited descriptor",
		"-1":                            "must be the number of an inherited descriptor",
		"1048575":                       "is not an open descriptor",
		strconv.Itoa(int(regular.Fd())): "is not a pipe or socket",
		strconv.Itoa(int(writer.Fd())):  "is write-only",
		strconv.Itoa(listening):         "is not a connected socket",
	} {
		file, err := openParentLifeline(value)
		if file != nil || err == nil || !strings.Contains(err.Error(), parentLifelineEnv) || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: file=%v err=%v, want %q", value, file, err, want)
		}
	}
}

func TestTakeParentLifelineHidesItFromChildProcesses(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	// A duplicate starts inheritable, like the descriptor libuv hands over.
	duplicate, err := syscall.Dup(int(reader.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(duplicate) }()
	t.Setenv(parentLifelineEnv, strconv.Itoa(duplicate))
	if got := takeParentLifeline(os.Getenv); got != strconv.Itoa(duplicate) {
		t.Fatalf("value %q, want %d", got, duplicate)
	}
	if _, set := os.LookupEnv(parentLifelineEnv); set {
		t.Fatal("the variable stays in the environment of child processes")
	}
	flags, err := unix.FcntlInt(uintptr(duplicate), unix.F_GETFD, 0)
	if err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("the descriptor is not close-on-exec: flags=%d err=%v", flags, err)
	}
	if got := takeParentLifeline(func(string) string { return "" }); got != "" {
		t.Fatalf("unset: %q", got)
	}
}
