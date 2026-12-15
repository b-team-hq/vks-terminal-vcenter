// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package toolbox

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/net/websocket"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
)

// fakeFiles is a pod's API with vks-terminal-files put over exec, as VKS Terminal's
// auth/internal/upload answers: a header line, ready (or refuse), the bytes, done.
type fakeFiles struct {
	fakeAPI
	missing  bool   // the pod's image has no vks-terminal-files
	refuse   string // a code to refuse every upload with
	commands [][]string
	header   UploadHeader
	got      bytes.Buffer
}

func (f *fakeFiles) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/exec") {
		f.fakeAPI.ServeHTTP(w, r)
		return
	}
	f.commands = append(f.commands, r.URL.Query()["command"])
	websocket.Server{
		Handshake: func(c *websocket.Config, _ *http.Request) error {
			c.Protocol = []string{"v4.channel.k8s.io"}
			return nil
		},
		Handler: f.exec,
	}.ServeHTTP(w, r)
}

func (f *fakeFiles) exec(ws *websocket.Conn) {
	defer ws.Close()
	send := func(ch byte, b []byte) { websocket.Message.Send(ws, append([]byte{ch}, b...)) }
	answer := func(a UploadAnswer) {
		b, _ := json.Marshal(a)
		send(kube.Stdout, append(b, '\n'))
	}
	end := func(ok bool) {
		if ok {
			send(kube.Status, []byte(`{"status":"Success"}`))
		} else {
			send(kube.Status, []byte(`{"status":"Failure","message":"command terminated with non-zero exit code"}`))
		}
	}
	if f.missing {
		send(kube.Status, []byte(`{"status":"Failure","message":"exec: \"/usr/local/bin/vks-terminal-files\": stat /usr/local/bin/vks-terminal-files: no such file or directory"}`))
		return
	}
	var in []byte
	var need int64 = -1
	for {
		var msg []byte
		if err := websocket.Message.Receive(ws, &msg); err != nil {
			return
		}
		if len(msg) == 0 || msg[0] != kube.Stdin {
			continue
		}
		in = append(in, msg[1:]...)
		if need < 0 {
			i := bytes.IndexByte(in, '\n')
			if i < 0 {
				continue
			}
			json.Unmarshal(in[:i], &f.header)
			in = in[i+1:]
			if f.refuse != "" {
				answer(UploadAnswer{Error: "refused", Code: f.refuse})
				end(false)
				return
			}
			need = 0
			for _, file := range f.header.Files {
				need += file.Size
			}
			answer(UploadAnswer{Ready: true})
		}
		if int64(len(in)) >= need {
			f.got.Write(in[:need])
			answer(UploadAnswer{Done: true, Saved: []string{f.header.Files[0].Name}})
			end(true)
			return
		}
	}
}

func filesManager(t *testing.T, f *fakeFiles) *Manager {
	t.Helper()
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	k, err := kube.New(srv.URL, ca, func() (string, error) { return "sa-token", nil })
	if err != nil {
		t.Fatal(err)
	}
	return &Manager{Kube: k, Namespace: "svc", Image: "img"}
}

func TestUpload(t *testing.T) {
	const user = "someone@vsphere.local"
	f := &fakeFiles{fakeAPI: fakeAPI{pod: testPod(user, "u1", "Running", nil)}}
	m := filesManager(t, f)
	body := bytes.Repeat([]byte("0123456789"), 10_000) // several frames
	h := UploadHeader{Dir: "notes", Files: []UploadFile{{Name: "a.txt", Size: int64(len(body))}}}
	a, err := m.Upload(t.Context(), user, h, bytes.NewReader(body))
	if err != nil || !a.Done || len(a.Saved) != 1 {
		t.Fatalf("upload: %+v, %v", a, err)
	}
	if !bytes.Equal(f.got.Bytes(), body) || f.header.Dir != "notes" || f.header.Files[0].Name != "a.txt" {
		t.Errorf("the pod got %d bytes, header %+v", f.got.Len(), f.header)
	}
	// The command takes nothing but put: the file's name goes on standard input.
	if got := strings.Join(f.commands[0], " "); got != FilesProgram+" put" {
		t.Errorf("command %q", got)
	}

	// A refusal comes back as the pod's answer.
	f.refuse = "exists"
	a, err = m.Upload(t.Context(), user, h, bytes.NewReader(body))
	if err != nil || a.Code != "exists" || a.Done {
		t.Errorf("refused: %+v, %v", a, err)
	}

	// A toolbox image without vks-terminal-files.
	f.refuse, f.missing = "", true
	a, err = m.Upload(t.Context(), user, h, bytes.NewReader(body))
	if err != nil || a.Code != "toolbox" {
		t.Errorf("no program: %+v, %v", a, err)
	}
}

// Only the user's own, running toolbox pod gets an upload: no exec otherwise.
func TestUploadOnlyToTheUsersToolbox(t *testing.T) {
	const user = "someone@vsphere.local"
	h := UploadHeader{Files: []UploadFile{{Name: "a", Size: 1}}}
	for name, pod := range map[string]map[string]any{
		"no pod":         nil,
		"pending":        testPod(user, "u1", "Pending", nil),
		"someone else's": testPod("other@vsphere.local", "u1", "Running", nil),
	} {
		f := &fakeFiles{fakeAPI: fakeAPI{pod: pod}}
		m := filesManager(t, f)
		if a, err := m.Upload(t.Context(), user, h, strings.NewReader("x")); err == nil || a.Done || len(f.commands) != 0 {
			t.Errorf("%s: %+v, %v, execs %d", name, a, err, len(f.commands))
		}
	}
	// A pod of another image than the server's is not one it made.
	pod := testPod(user, "u1", "Running", nil)
	pod["spec"] = map[string]any{"containers": []any{map[string]any{"image": "img"}, map[string]any{"image": "sidecar"}}}
	f := &fakeFiles{fakeAPI: fakeAPI{pod: pod}}
	if _, err := filesManager(t, f).Upload(t.Context(), user, h, strings.NewReader("x")); err == nil || len(f.commands) != 0 {
		t.Errorf("two containers: %v, execs %d", err, len(f.commands))
	}
}
