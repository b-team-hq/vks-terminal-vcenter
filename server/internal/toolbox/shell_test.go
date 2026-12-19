// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package toolbox

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/net/websocket"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
)

// execAPI answers the exec of ShellProgram --version as a pod in mode does: "has" (the program
// answers), "missing" (the exec fails), "broken" (no exec at all) or "other" (another program).
type execAPI struct {
	mu    sync.Mutex
	mode  string
	execs int
}

func (f *execAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.execs++
	mode := f.mode
	f.mu.Unlock()
	if mode == "broken" || !strings.HasSuffix(r.URL.Path, "/exec") {
		http.Error(w, "no exec here", http.StatusBadGateway)
		return
	}
	if c := r.URL.Query()["command"]; strings.Join(c, " ") != ShellProgram+" --version" {
		http.Error(w, "unexpected command", http.StatusBadRequest)
		return
	}
	websocket.Server{Handler: func(ws *websocket.Conn) {
		switch mode {
		case "has":
			websocket.Message.Send(ws, append([]byte{kube.Stdout}, "vks-terminal-shell 0.12.0\n"...))
			websocket.Message.Send(ws, append([]byte{kube.Status}, `{"status":"Success"}`...))
		case "other":
			websocket.Message.Send(ws, append([]byte{kube.Stdout}, "something else\n"...))
			websocket.Message.Send(ws, append([]byte{kube.Status}, `{"status":"Success"}`...))
		default:
			websocket.Message.Send(ws, append([]byte{kube.Status}, `{"status":"Failure","message":"exec: no such file or directory"}`...))
		}
	}}.ServeHTTP(w, r)
}

func TestHasShell(t *testing.T) {
	api := &execAPI{}
	srv := httptest.NewTLSServer(api)
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	k, err := kube.New(srv.URL, ca, func() (string, error) { return "sa-token", nil })
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{Kube: k, Namespace: "svc", Image: "img"}
	check := func(mode, uid string, want bool, execs int) {
		t.Helper()
		api.mu.Lock()
		api.mode, api.execs = mode, 0
		api.mu.Unlock()
		if got := m.hasShell(t.Context(), PodInfo{Name: "p", UID: uid}); got != want || api.execs != execs {
			t.Errorf("%s, pod %q: %v after %d execs, want %v after %d", mode, uid, got, api.execs, want, execs)
		}
	}
	check("has", "uid-1", true, 1)
	check("missing", "uid-1", true, 0) // asked once per pod
	check("missing", "uid-2", false, 1)
	check("has", "uid-2", false, 0)
	check("other", "uid-3", false, 1)
	// No answer: no, and asked again next time.
	check("broken", "uid-4", false, 1)
	check("has", "uid-4", true, 1)
	check("has", "", false, 0)
}

// TestShellProgram runs ShellCommand's command with the real vks-terminal-shell, its path in
// $VKS_TERMINAL_SHELL (a build of auth/cmd/vks-terminal-shell in vks-terminal-toolbox), dtach and bash,
// on a pseudo-terminal as the exec API would: the shell starts at its size, and a second connection
// ends the first and gets the same shell at its own size. make check-shell runs it; make check,
// without the program, skips it.
func TestShellProgram(t *testing.T) {
	program := os.Getenv("VKS_TERMINAL_SHELL")
	if program == "" {
		t.Skip("no $VKS_TERMINAL_SHELL")
	}
	for _, p := range []string{"dtach", "bash"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Fatalf("no %s", p)
		}
	}
	user := "vcenter-test-" + strconv.Itoa(os.Getpid())
	home := t.TempDir()
	os.WriteFile(home+"/.bash_profile", []byte("PS1='$ '\n"), 0o600)
	a := startTerminal(t, program, home, ShellCommand(user, 30, 100, true))
	a.expect("$ ")
	a.send(`echo "si""ze $(stty size)"` + "\r")
	a.expect("size 30 100")
	b := startTerminal(t, program, home, ShellCommand(user, 40, 120, true))
	a.ended()
	b.expect("$ ")
	b.send(`echo "si""ze $(stty size) $TERM"` + "\r")
	b.expect("size 40 120 xterm-256color")
	b.send("exit\r")
	b.ended()
	if _, err := os.Stat("/tmp/vks-terminal/" + user); err == nil {
		t.Error("the shell exited, but its socket is still there")
	}
}

// terminal is a command on a pseudo-terminal of its own.
type terminal struct {
	t    *testing.T
	pty  *os.File
	done chan struct{}
	mu   sync.Mutex
	out  strings.Builder
}

func ioctl(fd uintptr, req uint, arg unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(req), uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

// startTerminal runs command, with program in place of ShellProgram, on a new pseudo-terminal.
func startTerminal(t *testing.T, program, home string, command []string) *terminal {
	t.Helper()
	if command[0] != ShellProgram {
		t.Fatalf("command %q", command)
	}
	pty, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	var unlock int32
	var n uint32
	if err := ioctl(pty.Fd(), syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err != nil {
		t.Fatal(err)
	}
	if err := ioctl(pty.Fd(), syscall.TIOCGPTN, unsafe.Pointer(&n)); err != nil {
		t.Fatal(err)
	}
	tty, err := os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	cmd := exec.Command(program, command[1:]...)
	cmd.Env = append(os.Environ(), "HOME="+home)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	term := &terminal{t: t, pty: pty, done: make(chan struct{})}
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := pty.Read(b)
			term.mu.Lock()
			term.out.Write(b[:n])
			term.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	go func() { cmd.Wait(); close(term.done) }()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-term.done
		pty.Close()
	})
	return term
}

func (term *terminal) output() string {
	term.mu.Lock()
	defer term.mu.Unlock()
	return term.out.String()
}

func (term *terminal) send(s string) {
	if _, err := term.pty.Write([]byte(s)); err != nil {
		term.t.Fatal(err)
	}
}

func (term *terminal) expect(s string) {
	term.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if strings.Contains(term.output(), s) {
			return
		}
	}
	term.t.Fatalf("the terminal never showed %q; it shows:\n%s", s, term.output())
}

func (term *terminal) ended() {
	term.t.Helper()
	select {
	case <-term.done:
	case <-time.After(10 * time.Second):
		term.t.Fatalf("still attached; the terminal shows:\n%s", term.output())
	}
}
