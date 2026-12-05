//go:build unix

package main

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The real stop wiring of the gateway in a child process: the
// signal.Notify channel listenForStops builds, awaitFirstStop and the
// watchers, with real signals and a real lifeline, and os.Exit for a forced
// exit. Only the drain is a stand-in (it sleeps), so no database is needed.
// A double delivery drains once; a later signal forces 130/143; the end of
// the lifeline drains like a first SIGTERM. Each step waits for the child's
// line that proves the previous one arrived, so the kernel never merges two
// pending deliveries of one signal into one.
const stopChildEnv = "GATEWAY_TEST_STOP_CHILD_DRAIN"

type stopChild struct {
	t        *testing.T
	cmd      *exec.Cmd
	lines    *bufio.Scanner
	output   strings.Builder
	lifeline *os.File
}

func (c *stopChild) expect(text string) {
	c.t.Helper()
	for !strings.Contains(c.output.String(), text) {
		if !c.lines.Scan() {
			c.t.Fatalf("child output ended before %q: %s", text, c.output.String())
		}
		c.output.WriteString(c.lines.Text() + "\n")
	}
}

func (c *stopChild) send(number syscall.Signal) {
	c.t.Helper()
	if err := c.cmd.Process.Signal(number); err != nil {
		c.t.Fatal(err)
	}
}

func TestStopWiringInAChildProcess(t *testing.T) {
	if drain := os.Getenv(stopChildEnv); drain != "" {
		runStopChild(drain)
		return
	}
	for _, test := range []struct {
		name     string
		drain    string
		lifeline bool
		stop     func(c *stopChild)
		exit     int
		log      []string
	}{
		{"the same SIGTERM twice drains once", "1s", false, func(c *stopChild) {
			c.send(syscall.SIGTERM)
			c.expect("draining terminated")
			c.send(syscall.SIGTERM)
		}, 0, []string{"gateway stop signal repeated, ignored"}},
		{"a second Ctrl+C after the window forces 130", "5s", false, func(c *stopChild) {
			c.send(syscall.SIGINT)
			c.expect("draining interrupt")
			time.Sleep(repeatedSignalWindow + 200*time.Millisecond)
			c.send(syscall.SIGINT)
		}, 130, []string{"gateway forced exit"}},
		{"a later SIGTERM forces 143", "5s", false, func(c *stopChild) {
			c.send(syscall.SIGTERM)
			c.expect("draining terminated")
			time.Sleep(repeatedSignalWindow + 200*time.Millisecond)
			c.send(syscall.SIGTERM)
		}, 143, []string{"gateway forced exit"}},
		{"the end of the lifeline drains", "500ms", true, func(c *stopChild) {
			_ = c.lifeline.Close()
		}, 0, []string{"gateway parent launcher gone", "draining parent lifeline closed"}},
		{"a lifeline that ends during a signal's drain changes nothing", "5s", true, func(c *stopChild) {
			c.send(syscall.SIGTERM)
			c.expect("draining terminated")
			time.Sleep(repeatedSignalWindow + 200*time.Millisecond)
			_ = c.lifeline.Close()
			c.expect("gateway parent lifeline closed while draining, ignored")
			c.send(syscall.SIGKILL) // the drain itself is the stand-in's sleep
		}, -1, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(os.Args[0], "-test.run=^TestStopWiringInAChildProcess$")
			cmd.Env = append(os.Environ(), stopChildEnv+"="+test.drain)
			c := &stopChild{t: t, cmd: cmd}
			var reader *os.File
			if test.lifeline {
				var err error
				reader, c.lifeline, err = os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				cmd.ExtraFiles = []*os.File{reader}
				cmd.Env = append(cmd.Env, parentLifelineEnv+"=3")
				defer func() { _ = c.lifeline.Close() }()
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = cmd.Stdout
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cmd.Process.Kill() }()
			if reader != nil {
				_ = reader.Close() // the child holds its own copy now
			}
			c.lines = bufio.NewScanner(stdout)
			c.expect("ready")
			test.stop(c)
			for c.lines.Scan() {
				c.output.WriteString(c.lines.Text() + "\n")
			}
			err = cmd.Wait()
			exit := 0
			var exited *exec.ExitError
			if errors.As(err, &exited) {
				exit = exited.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if exit != test.exit {
				t.Fatalf("exit=%d, want %d: %s", exit, test.exit, c.output.String())
			}
			for _, want := range test.log {
				if !strings.Contains(c.output.String(), want) {
					t.Fatalf("missing %q: %s", want, c.output.String())
				}
			}
			if strings.Count(c.output.String(), "draining ") != 1 {
				t.Fatalf("want one drain: %s", c.output.String())
			}
		})
	}
}

// runStopChild is the child: the gateway's stop wiring around a drain that
// only sleeps, then exits 0 as the gateway does after a drain.
func runStopChild(drain string) {
	delay, err := time.ParseDuration(drain)
	if err != nil {
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	lifeline, err := openParentLifeline(takeParentLifeline(os.Getenv))
	if err != nil {
		fmt.Println(err)
		os.Exit(2)
	}
	stops := listenForStops(lifeline, log)
	fmt.Println("ready")
	first, stopped := awaitFirstStop(stops, make(chan struct{}), log, log, os.Exit)
	if !stopped {
		os.Exit(3)
	}
	fmt.Println("draining " + first.String())
	time.Sleep(delay)
	os.Exit(0)
}
