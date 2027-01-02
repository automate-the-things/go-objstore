// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

// Package servertest runs a server command as a process of its own and checks
// how it stops. The process is the test binary of the command, so no build step
// is needed: TestMain calls Main, and a test hands Start the exec.Cmd to run.
package servertest

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

const (
	// addrEnv is set in the process that runs the command. Its value is the TCP
	// address of the transport, or "none".
	addrEnv = "OBJSTORE_SERVERTEST_ADDR"
	noAddr  = "none"

	// Lines the store prints when it has closed.
	closedAfterTransport  = "servertest: store closed, transport stopped"
	closedBeforeTransport = "servertest: store closed, transport still open"

	// limit bounds the start and the stop of a command.
	limit = 25 * time.Second
)

// Main runs command in a process that Start made, and the tests otherwise.
func Main(m *testing.M, command func()) {
	addr := os.Getenv(addrEnv)
	if addr == "" {
		os.Exit(m.Run())
	}
	factory.RegisterStorage("local", func(settings map[string]string, creds common.Credentials) (common.Storage, error) {
		inner, ok := local.New().(*local.Local)
		if !ok {
			return nil, errors.New("servertest: local.New is not a local store")
		}
		return &store{Local: inner, addr: addr}, inner.Configure(settings, creds)
	})
	command()
	os.Exit(0)
}

// store is a local store that says when it has closed.
type store struct {
	*local.Local
	addr string
}

// Close takes a moment, like a store with a lifecycle pass under way, so that a
// command that does not wait for it ends first.
func (s *store) Close() {
	line := closedAfterTransport
	if s.addr != noAddr && dial(s.addr) {
		line = closedBeforeTransport
	}
	s.Local.Close()
	time.Sleep(200 * time.Millisecond)
	fmt.Fprintln(os.Stderr, line)
}

// Process is a running server command.
type Process struct {
	t     *testing.T
	cmd   *exec.Cmd
	stdin io.Closer
	lines chan string
	seen  []string
}

// Start runs cmd, which a test makes of its own test binary, os.Args[0], and the
// arguments of the command. It adds those of a store in a new directory and the
// environment that Main looks for. addr is the TCP address the transport of the
// command listens on, or empty when it has none. Its stdin stays open until the
// process has ended.
func Start(t *testing.T, cmd *exec.Cmd, addr string) *Process {
	t.Helper()
	if addr == "" {
		addr = noAddr
	}
	cmd.Args = slices.Insert(cmd.Args, 1, "-path", t.TempDir(), "-lifecycle-run", "-lifecycle-interval", "1s")
	cmd.Env = append(cmd.Environ(), addrEnv+"="+addr)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	p := &Process{t: t, cmd: cmd, stdin: stdin, lines: make(chan string, 1024)}
	go func() {
		defer close(p.lines)
		for scanner := bufio.NewScanner(stderr); scanner.Scan(); {
			p.lines <- scanner.Text()
		}
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = stdin.Close()
	})
	return p
}

// WaitFor waits until the command has logged text.
func (p *Process) WaitFor(text string) {
	p.t.Helper()
	if !p.readUntil(text) {
		p.t.Fatalf("the command did not log %q:\n%s", text, strings.Join(p.seen, "\n"))
	}
}

// Terminate sends SIGTERM to the command.
func (p *Process) Terminate() {
	p.t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		p.t.Fatal(err)
	}
}

// CheckStopped waits until the command has ended, and checks its exit code and
// that it closed its store after its transport had stopped.
func (p *Process) CheckStopped(wantCode int) {
	p.t.Helper()
	p.readUntil("")
	if p.lines != nil {
		p.t.Fatalf("the command did not stop:\n%s", strings.Join(p.seen, "\n"))
	}
	err := p.cmd.Wait()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		p.t.Fatal(err)
	}
	if code := p.cmd.ProcessState.ExitCode(); code != wantCode {
		p.t.Errorf("exit code = %d, want %d", code, wantCode)
	}
	if !slices.Contains(p.seen, closedAfterTransport) {
		p.t.Errorf("the command did not close its store after the transport had stopped:\n%s", strings.Join(p.seen, "\n"))
	}
}

// readUntil reads the log up to a line that contains text, and reports whether
// there was one. An empty text reads up to the end of the log, which sets
// p.lines to nil.
func (p *Process) readUntil(text string) bool {
	timeout := time.After(limit)
	for {
		select {
		case line, ok := <-p.lines:
			if !ok {
				p.lines = nil
				return false
			}
			p.seen = append(p.seen, line)
			if text != "" && strings.Contains(line, text) {
				return true
			}
		case <-timeout:
			return false
		}
	}
}

// FreeAddr returns a TCP address of this host that nothing listens on.
func FreeAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().String()
}

// WaitOpen waits until something listens on the TCP address addr.
func WaitOpen(t *testing.T, addr string) {
	t.Helper()
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if dial(addr) {
			return
		}
	}
	t.Fatalf("nothing listens on %s", addr)
}

// dial reports whether something listens on the TCP address addr.
func dial(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
