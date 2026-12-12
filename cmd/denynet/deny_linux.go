package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// innerFlag starts the second stage, inside the new namespaces.
const innerFlag = "-inner"

// deny runs the command in a new user and network namespace. This first
// stage stays in the host's namespace and serves each owned service port on
// a Unix socket in a private directory; the second stage (inner) listens on
// the same port on the namespace's loopback and relays to that socket.
func deny(argv []string, ports []int, stderr io.Writer) int {
	dir, err := os.MkdirTemp("", "denynet-")
	if err != nil {
		fmt.Fprintln(stderr, "denynet:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	args := []string{"", innerFlag, dir}
	for _, port := range ports {
		listener, err := net.Listen("unix", filepath.Join(dir, strconv.Itoa(port)))
		if err != nil {
			fmt.Fprintln(stderr, "denynet:", err)
			return 1
		}
		defer listener.Close()
		go relay(listener, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		args = append(args, strconv.Itoa(port))
	}
	self, err := ownExecutable()
	if err != nil {
		fmt.Fprintln(stderr, "denynet:", err)
		return 1
	}
	args[0] = self
	args = append(append(args, "--"), argv...)
	uid, gid := os.Getuid(), os.Getgid()
	// Pdeathsig follows the thread that started the child: keep it.
	runtime.LockOSThread()
	process, err := os.StartProcess(self, args, &os.ProcAttr{ // #nosec G702 -- this executable's second stage, with the command on its own command line
		Env:   os.Environ(),
		Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
		Sys: &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}},
			// The same user inside, so file permissions mean what they mean
			// outside; the one capability lets the second stage bring the
			// loopback up, and it drops it before running the command.
			AmbientCaps: []uintptr{unix.CAP_NET_ADMIN},
			Pdeathsig:   syscall.SIGKILL,
		},
	})
	if err != nil {
		fmt.Fprintln(stderr, "denynet: cannot create a user and network namespace (unprivileged user namespaces may be off: kernel.unprivileged_userns_clone, user.max_user_namespaces, kernel.apparmor_restrict_unprivileged_userns):", err)
		return 1
	}
	stop := forwardSignals(process)
	state, err := process.Wait()
	stop()
	if err != nil {
		fmt.Fprintln(stderr, "denynet:", err)
		return 1
	}
	return exitStatus(state)
}

// inner runs inside the namespaces: dir, the relayed ports, "--", the
// command.
func inner(args []string, stderr io.Writer) int {
	separator := slices.Index(args, "--")
	if separator < 1 || separator == len(args)-1 {
		fmt.Fprintln(stderr, "denynet: malformed second stage")
		return 2
	}
	dir, ports, argv := args[0], args[1:separator], args[separator+1:]
	if err := loopbackUp(); err != nil {
		fmt.Fprintln(stderr, "denynet: cannot bring the namespace's loopback up:", err)
		return 1
	}
	for _, port := range ports {
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
		if err != nil {
			fmt.Fprintln(stderr, "denynet:", err)
			return 1
		}
		go relay(listener, "unix", filepath.Join(dir, port))
		// localhost may resolve to ::1 first; without IPv6 there is none.
		if listener, err := net.Listen("tcp", net.JoinHostPort("::1", port)); err == nil {
			go relay(listener, "unix", filepath.Join(dir, port))
		}
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		fmt.Fprintln(stderr, "denynet:", err)
		return 1
	}
	// The command runs without the capability: ambient capabilities are a
	// property of the thread, and this one starts the child.
	runtime.LockOSThread()
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		fmt.Fprintln(stderr, "denynet:", err)
		return 1
	}
	process, err := os.StartProcess(path, argv, &os.ProcAttr{ // #nosec G702 -- running the command on its own command line, network denied, is what this test wrapper is for
		Env:   os.Environ(),
		Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
		Sys:   &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL},
	})
	if err != nil {
		fmt.Fprintln(stderr, "denynet:", err)
		return 1
	}
	stop := forwardSignals(process)
	state, err := process.Wait()
	stop()
	if err != nil {
		fmt.Fprintln(stderr, "denynet:", err)
		return 1
	}
	return exitStatus(state)
}

func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	request, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, request); err != nil {
		return err
	}
	request.SetUint16(request.Uint16() | unix.IFF_UP)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, request)
}

// relay serves every connection to listener by a connection to address,
// until the listener closes.
func relay(listener net.Listener, network, address string) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			target, err := net.Dial(network, address) // #nosec G704 -- a loopback port or a Unix socket in its private directory, from this wrapper's own arguments
			if err != nil {
				return
			}
			defer target.Close()
			done := make(chan struct{})
			go func() {
				copyHalf(target, conn)
				close(done)
			}()
			copyHalf(conn, target)
			<-done
		}()
	}
}

// copyHalf copies one direction and then passes the end of the stream on,
// so a client that half-closes is seen to.
func copyHalf(destination, source net.Conn) {
	_, _ = io.Copy(destination, source)
	if half, ok := destination.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
	}
}

// namespace names this process's network namespace.
func namespace() string {
	link, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return ""
	}
	return link
}

// forwardSignals relays the signals a test runner sends (interrupt,
// termination, SIGQUIT for a goroutine dump) to the child until stop.
func forwardSignals(process *os.Process) (stop func()) {
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-signals:
				_ = process.Signal(sig)
			case <-done:
				return
			}
		}
	}()
	return func() {
		signal.Stop(signals)
		close(done)
	}
}

// A nested stage runs the current inode, including when the build name was replaced.
func ownExecutable() (string, error) { return "/proc/self/exe", nil }
