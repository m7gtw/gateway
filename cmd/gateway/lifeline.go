package main

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
)

// parentLifelineEnv names the descriptor through which a launcher that
// started the gateway in a process group of its own (the NPX launcher on
// macOS and Linux) tells the gateway it is gone. The launcher keeps the
// other end of a pipe open and never writes to it; when the launcher dies,
// SIGKILL included (`timeout -k`, `kill -9 -PGID`, a test runner's group
// kill, a crash), the kernel closes that end and the gateway reads EOF. The
// gateway then drains as on a first SIGTERM instead of running on as an
// orphan that keeps its port. A launcher sets it; the native binary started
// any other way never needs it, and nothing sets it by default.
const parentLifelineEnv = "GATEWAY_PARENT_LIFELINE_FD"

// parentLifelineClosed is the stop that a closed lifeline delivers on the
// gateway's signal channel, so it starts the same drain as a signal.
type parentLifelineClosed struct{}

func (parentLifelineClosed) String() string { return "parent lifeline closed" }
func (parentLifelineClosed) Signal()        {}

// takeParentLifeline reads GATEWAY_PARENT_LIFELINE_FD first thing at boot,
// before any subcommand or secret-manager CLI (aws, az) can start: the
// launcher's libuv hands the descriptor over inheritable, and a process the
// gateway starts that held it would keep the launcher waiting after the
// gateway is gone. A parsable descriptor is marked close-on-exec at once, and
// the variable leaves the environment, so no child process inherits either.
// The value is returned for openParentLifeline to check; nothing else reads
// it.
func takeParentLifeline(getenv func(string) string) string {
	raw := getenv(parentLifelineEnv)
	if raw == "" {
		return ""
	}
	if fd, err := strconv.Atoi(raw); err == nil && fd >= 3 {
		markLifelineCloseOnExec(fd)
	}
	_ = os.Unsetenv(parentLifelineEnv)
	return raw
}

// openParentLifeline returns the descriptor named by the value of
// GATEWAY_PARENT_LIFELINE_FD (from takeParentLifeline), or nil when it is
// empty. A value that is not the readable end of a pipe or of a connected
// socket, 3 or above, is refused: a mistyped or stale value would otherwise
// leave the gateway without the protection the launcher asked for, watch a
// descriptor that means something else, or drain right after boot when the
// first read fails.
func openParentLifeline(raw string) (*os.File, error) {
	if raw == "" {
		return nil, nil
	}
	fd, err := strconv.Atoi(raw)
	if err != nil || fd < 3 {
		return nil, fmt.Errorf("%s must be the number of an inherited descriptor, 3 or above, got %q", parentLifelineEnv, raw)
	}
	file, err := inheritedLifeline(fd)
	if err != nil {
		return nil, fmt.Errorf("%s=%d %w", parentLifelineEnv, fd, err)
	}
	return file, nil
}

// watchParentLifeline reads the lifeline until it ends, then delivers one
// parentLifelineClosed stop. Anything written to it is discarded: the
// launcher never writes, and only the end matters. The send does not block,
// so a gateway that already stopped reading its signals never hangs here.
func watchParentLifeline(lifeline io.ReadCloser, stops chan<- os.Signal, log *slog.Logger) {
	defer func() { _ = lifeline.Close() }()
	_, err := io.Copy(io.Discard, lifeline)
	if err != nil && !errors.Is(err, os.ErrClosed) {
		log.Warn("gateway parent lifeline failed", "error", err)
	} else {
		log.Warn("gateway parent launcher gone", "reason", "parent lifeline closed")
	}
	select {
	case stops <- parentLifelineClosed{}:
	default:
	}
}
