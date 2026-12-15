package toolbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
)

// FilesProgram is the toolbox image's command for uploads: vks-terminal-files, from VKS Terminal's
// auth/cmd/vks-terminal-files. `vks-terminal-files put` reads a header line of JSON and then the
// files' bytes on standard input, writes them into the home folder, and answers with lines of JSON
// (UploadAnswer). It takes nothing in its arguments.
const FilesProgram = "/usr/local/bin/vks-terminal-files"

// UploadHeader is the first line vks-terminal-files put reads.
type UploadHeader struct {
	Dir     string       `json:"dir"`
	Replace bool         `json:"replace"`
	Files   []UploadFile `json:"files"`
	// Check: only check the upload (names, existing files, room), and answer done or why not,
	// without reading any bytes.
	Check bool `json:"check,omitempty"`
}

// UploadFile is one file of an upload.
type UploadFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// UploadAnswer is a line vks-terminal-files put answers with.
type UploadAnswer struct {
	Ready bool   `json:"ready,omitempty"`
	Done  bool   `json:"done,omitempty"`
	Error string `json:"error,omitempty"`
	// Code: bad, name, exists, space, stopped, write; or, from here, toolbox (the pod cannot take
	// uploads) and connection.
	Code   string   `json:"code,omitempty"`
	Exists []string `json:"exists,omitempty"`
	Free   int64    `json:"free,omitempty"`
	Need   int64    `json:"need,omitempty"`
	Saved  []string `json:"saved,omitempty"`
}

// ErrNoToolbox: the user has no toolbox pod to upload to.
var ErrNoToolbox = errors.New("you have no toolbox pod: open the terminal first")

// uploadFrame is the most each stdin frame of an upload carries.
const uploadFrame = 32 << 10

// uploadFinish is how long, after the last byte, the pod has to say the files are in place.
const uploadFinish = 2 * time.Minute

// Upload sends one upload into the user's toolbox pod, read from body, to vks-terminal-files put,
// and returns the pod's last answer: Done, or a refusal or failure (with Error and Code). Only the
// user's own pod, running the configured image, takes uploads: an outdated pod would take them, but
// a pod that is not the user's toolbox never gets a byte. The error is for when there is no answer
// to give (ErrNoToolbox, or the pod could not be reached).
func (m *Manager) Upload(ctx context.Context, user string, h UploadHeader, body io.Reader) (UploadAnswer, error) {
	p, err := m.mine(ctx, user)
	switch {
	case err != nil:
		return UploadAnswer{}, err
	case p == nil || p.Metadata.DeletionTimestamp != nil || p.Status.Phase != "Running":
		return UploadAnswer{}, ErrNoToolbox
	case !m.runsImage(p) && !outdated(p, m.Image):
		return UploadAnswer{}, fmt.Errorf("pod %s is not a toolbox pod this server knows", PodName(user))
	}
	header, err := json.Marshal(h)
	if err != nil {
		return UploadAnswer{}, err
	}
	conn, err := m.Kube.Exec(ctx, m.Namespace, PodName(user), Container, []string{FilesProgram, "put"}, false)
	if err != nil {
		return UploadAnswer{}, err
	}
	u := &upload{conn: conn, answers: make(chan UploadAnswer, 4)}
	defer u.close()
	stop := context.AfterFunc(ctx, u.close)
	defer stop()
	go u.receive()
	if err := u.send(append(header, '\n')); err != nil {
		return UploadAnswer{}, fmt.Errorf("uploading to pod %s: %w", PodName(user), err)
	}
	a, ok := <-u.answers
	if !ok {
		return u.ended(), nil
	}
	if !a.Ready {
		return a, nil
	}
	buf := make([]byte, uploadFrame)
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			if err := u.send(buf[:n]); err != nil {
				break // the pod ended the upload: its answer says why
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			// The browser's request broke off: the pod is left waiting, so end the exec, which ends
			// the command, and it removes its unfinished file.
			u.close()
			return UploadAnswer{Error: "the upload broke off: " + rerr.Error(), Code: "stopped"}, nil
		}
	}
	timer := time.NewTimer(uploadFinish)
	defer timer.Stop()
	select {
	case a, ok := <-u.answers:
		if ok {
			return a, nil
		}
		return u.ended(), nil
	case <-timer.C:
		return UploadAnswer{Error: "the toolbox pod did not confirm the upload", Code: "connection"}, nil
	}
}

// upload is one exec of vks-terminal-files put.
type upload struct {
	conn    *websocket.Conn
	answers chan UploadAnswer // closed when the exec ends
	once    sync.Once

	mu     sync.Mutex
	status error  // the exec's final status, once it came (nil: success)
	stderr string // what it printed there
	got    bool   // a status came
}

func (u *upload) close() { u.once.Do(func() { u.conn.Close() }) }

func (u *upload) send(b []byte) error {
	return websocket.Message.Send(u.conn, append([]byte{kube.Stdin}, b...))
}

// receive reads the exec's answers, one JSON line each, until it ends.
func (u *upload) receive() {
	defer close(u.answers)
	var line strings.Builder
	for {
		var msg []byte
		if err := websocket.Message.Receive(u.conn, &msg); err != nil {
			return
		}
		if len(msg) == 0 {
			continue
		}
		switch msg[0] {
		case kube.Stdout:
			line.Write(msg[1:])
			for {
				s := line.String()
				i := strings.IndexByte(s, '\n')
				if i < 0 {
					break
				}
				line.Reset()
				line.WriteString(s[i+1:])
				var a UploadAnswer
				if json.Unmarshal([]byte(s[:i]), &a) == nil {
					u.answers <- a
					if a.Done || a.Error != "" {
						return
					}
				}
			}
		case kube.Stderr:
			u.mu.Lock()
			if len(u.stderr) < 4096 {
				u.stderr += string(msg[1:])
			}
			u.mu.Unlock()
		case kube.Status:
			u.mu.Lock()
			u.got, u.status = true, kube.ExecStatus(msg[1:])
			u.mu.Unlock()
			return
		}
	}
}

// ended is the answer for an exec that ended without one: a toolbox without FilesProgram, or a
// connection that dropped.
func (u *upload) ended() UploadAnswer {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.got && u.status != nil {
		msg := u.status.Error() + " " + strings.TrimSpace(u.stderr)
		if strings.Contains(msg, "no such file") || strings.Contains(msg, "not found") {
			return UploadAnswer{Code: "toolbox", Error: "your toolbox pod runs an earlier toolbox image, which cannot take uploads"}
		}
		return UploadAnswer{Code: "connection", Error: strings.TrimSpace(msg)}
	}
	return UploadAnswer{Code: "connection", Error: "the connection to your toolbox pod ended"}
}
