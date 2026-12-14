// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package app is the server's HTTP side: the plugin's manifest and page, the API the page calls,
// and the terminal connection.
//
// Every API call carries the user's vSphere Client session token in the X-VC-Session header;
// vCenter says who the user is (package identity). The password, sent once to sign in, goes to
// the Supervisor and is dropped. The user's Supervisor token stays in memory (package tokens).
package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/identity"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/tokens"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/toolbox"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/wcp"
)

// Identifier says who a vSphere Client session token belongs to (identity.Checker).
type Identifier interface {
	Check(ctx context.Context, sessionToken, privilege string) (identity.User, error)
}

// Supervisor signs users in (wcp.Client).
type Supervisor interface {
	Login(ctx context.Context, user string, password []byte) (wcp.Token, error)
	Cluster(ctx context.Context, supervisor wcp.Token, namespace, name string) (wcp.Cluster, error)
	Namespaces(ctx context.Context, supervisor wcp.Token) ([]string, error)
}

// Toolboxes manages the users' toolbox pods (toolbox.Manager).
type Toolboxes interface {
	Ensure(ctx context.Context, user string, progress func(string)) (toolbox.PodInfo, error)
	Setup(ctx context.Context, pod toolbox.PodInfo, files []toolbox.File) error
	Shell(ctx context.Context, user, name string, rows, cols int) (*websocket.Conn, error)
	Wipe(ctx context.Context, user string) error
	Delete(ctx context.Context, user string) error
	Users(ctx context.Context) ([]string, error)
}

// App serves the plugin.
type App struct {
	Version   string
	Privilege string // the vCenter privilege users need
	Identity  Identifier
	WCP       Supervisor
	Kube      *kube.Client // as the service account; As(token) for a user
	Toolbox   Toolboxes
	Store     *tokens.Store
	Web       fs.FS // the page's files
	Manifest  []byte
	// Refresh is how long a pod's setup stands before a new connection redoes it (finding new
	// clusters).
	Refresh time.Duration
	// IdleSignOut signs out a user who has neither opened a terminal nor typed in one for this
	// long (Run checks every minute). Zero never does.
	IdleSignOut time.Duration

	// wipes are the users whose tokens could not be removed from their toolbox pod, for Run to
	// try again.
	wipesMu sync.Mutex
	wipes   map[string]*retry
}

// retry is when to try removing a user's tokens from their pod again, and how long to wait after
// that attempt if it fails too.
type retry struct {
	next time.Time
	wait time.Duration
}

// Wipe retries start a minute apart and double, up to maxWipeWait.
const maxWipeWait = 30 * time.Minute

// Run does the server's background work until ctx ends: first it removes the tokens from every
// toolbox pod whose user is not signed in here (a restart forgot them all, but the pods kept
// theirs), then, every minute, it tries again what could not be removed (listing the pods
// included), and signs out the users whose sign-in has expired or who have been idle for
// IdleSignOut.
func (a *App) Run(ctx context.Context) {
	listed := a.WipeOrphans(ctx)
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !listed {
				listed = a.WipeOrphans(ctx)
			}
			a.RetryWipes(ctx, time.Now())
			a.SignOutExpired(ctx)
			if a.IdleSignOut > 0 {
				a.SignOutIdle(ctx)
			}
		}
	}
}

// WipeOrphans removes the tokens from the toolbox pods of users who are not signed in. A pod it
// cannot wipe is left to RetryWipes. It reports whether it could list the pods.
func (a *App) WipeOrphans(ctx context.Context) bool {
	users, err := a.Toolbox.Users(ctx)
	if err != nil {
		log.Printf("removing tokens from toolbox pods (trying again in a minute): %v", err)
		return false
	}
	for _, name := range users {
		func() {
			unlock := a.Store.LockPod(name)
			defer unlock()
			if _, ok := a.Store.Get(name); ok {
				return
			}
			if err := a.Toolbox.Wipe(ctx, name); err != nil {
				log.Printf("removing the tokens of %s from their toolbox pod (will try again): %v", name, err)
				a.wipeLater(name)
			}
		}()
	}
	return true
}

// wipeLater has RetryWipes try again to remove the user's tokens from their pod.
func (a *App) wipeLater(name string) {
	a.wipesMu.Lock()
	defer a.wipesMu.Unlock()
	if a.wipes == nil {
		a.wipes = map[string]*retry{}
	}
	if _, ok := a.wipes[name]; !ok {
		a.wipes[name] = &retry{next: time.Now().Add(time.Minute), wait: time.Minute}
	}
}

// PendingWipes are the users whose tokens are still to be removed from their toolbox pod.
func (a *App) PendingWipes() []string {
	a.wipesMu.Lock()
	defer a.wipesMu.Unlock()
	names := make([]string, 0, len(a.wipes))
	for name := range a.wipes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// RetryWipes tries again, for each user whose turn has come by now, to remove their tokens from
// their toolbox pod. It holds the pod against a setup while it does, and drops the retry if the
// user has signed in again and their pod already has the new sign-in's tokens.
func (a *App) RetryWipes(ctx context.Context, now time.Time) {
	a.wipesMu.Lock()
	var due []string
	for name, r := range a.wipes {
		if !now.Before(r.next) {
			due = append(due, name)
		}
	}
	a.wipesMu.Unlock()
	sort.Strings(due)
	for _, name := range due {
		err := func() error {
			unlock := a.Store.LockPod(name)
			defer unlock()
			if tok, ok := a.Store.Get(name); ok && a.Store.Setup(name).Session == tokens.Digest(tok.Value) {
				return nil // the setup since replaced the old tokens
			}
			return a.Toolbox.Wipe(ctx, name)
		}()
		var wait time.Duration
		a.wipesMu.Lock()
		if r := a.wipes[name]; r != nil {
			if err == nil {
				delete(a.wipes, name)
			} else {
				r.wait = min(2*r.wait, maxWipeWait)
				r.next, wait = now.Add(r.wait), r.wait
			}
		}
		a.wipesMu.Unlock()
		if err != nil {
			log.Printf("still could not remove the tokens of %s from their toolbox pod (trying again in %s): %v", name, wait, err)
		} else {
			log.Printf("removed the tokens of %s from their toolbox pod", name)
		}
	}
}

// SignOutExpired signs out every user whose sign-in has run out, idle or not: it ends their open
// terminals, which could no longer reach the Supervisor or the clusters, and removes the expired
// tokens from their pod.
func (a *App) SignOutExpired(ctx context.Context) {
	for _, name := range a.Store.Expired() {
		if err := a.signOut(ctx, name, "Your sign-in has expired: sign in again."); err != nil {
			log.Printf("signed out %s (sign-in expired), but could not remove the tokens from the toolbox pod: %v", name, err)
		} else {
			log.Printf("signed out %s (sign-in expired)", name)
		}
	}
}

// SignOutIdle signs out every user who has been idle for IdleSignOut.
func (a *App) SignOutIdle(ctx context.Context) {
	for _, name := range a.Store.Idle(a.IdleSignOut) {
		why := fmt.Sprintf("Signed out after %s without use: sign in again.", a.IdleSignOut)
		if err := a.signOut(ctx, name, why); err != nil {
			log.Printf("signed out %s (idle), but could not remove the tokens from the toolbox pod: %v", name, err)
		} else {
			log.Printf("signed out %s (idle)", name)
		}
	}
}

// signOut forgets the user's tokens here, ends their open terminals with reason why, and removes
// the tokens from their toolbox pod. It waits for a setup under way to finish first, so that the
// setup cannot write the tokens back afterwards.
func (a *App) signOut(ctx context.Context, name, why string) error {
	for _, end := range a.Store.Delete(name) {
		go end(why) // a stalled connection must not hold up the sign-out
	}
	unlock := a.Store.LockPod(name)
	defer unlock()
	err := a.Toolbox.Wipe(ctx, name)
	if err != nil {
		a.wipeLater(name)
	}
	return err
}

// Handler serves everything.
func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("GET /plugin.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(a.Manifest)
	})
	mux.HandleFunc("POST /api/session", a.session)
	mux.HandleFunc("POST /api/signin", a.signin)
	mux.HandleFunc("POST /api/signout", a.signout)
	mux.HandleFunc("POST /api/ticket", a.ticket)
	mux.HandleFunc("POST /api/toolbox/delete", a.deleteToolbox)
	mux.Handle("GET /api/terminal", websocket.Server{
		// The ticket, not the origin, says who may connect: it is single-use and was issued to a
		// user vCenter vouched for.
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler:   a.terminal,
	})
	files := http.FileServerFS(a.Web)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; "+
			"style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; "+
			"frame-ancestors 'self'; base-uri 'none'; form-action 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			// Served as it is: the file server would redirect index.html to ./
			page, err := fs.ReadFile(a.Web, "index.html")
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(page)
			return
		}
		files.ServeHTTP(w, r)
	})
	return logRequests(mux)
}

// logRequests logs each request's method, path and status: never its query (a terminal ticket),
// headers (vCenter's cookies, the session token) or body (the password).
func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &recorder{ResponseWriter: w, code: http.StatusOK}
		start := time.Now()
		h.ServeHTTP(rec, r)
		if r.URL.Path != "/healthz" {
			log.Printf("%s %s %d %s", r.Method, r.URL.Path, rec.code, time.Since(start).Round(time.Millisecond))
		}
	})
}

type recorder struct {
	http.ResponseWriter
	code int
}

func (r *recorder) WriteHeader(code int) { r.code = code; r.ResponseWriter.WriteHeader(code) }

// Hijack lets the websocket take the connection over.
func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("this connection cannot be taken over")
	}
	r.code = http.StatusSwitchingProtocols
	return h.Hijack()
}

// Flush passes on flushes.
func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

type apiError struct {
	Error string `json:"error"`
	// Code tells the page what to do: "session" (reload), "privilege", "signin" (ask for the
	// password) or "" (show it).
	Code string `json:"code,omitempty"`
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// user checks the request's vSphere Client session. It writes the error itself.
func (a *App) user(w http.ResponseWriter, r *http.Request) (identity.User, bool) {
	u, err := a.Identity.Check(r.Context(), r.Header.Get("X-VC-Session"), a.Privilege)
	var pe *identity.PrivilegeError
	switch {
	case err == nil:
		return u, true
	case errors.Is(err, identity.ErrSession):
		writeJSON(w, http.StatusUnauthorized, apiError{err.Error(), "session"})
	case errors.As(err, &pe):
		writeJSON(w, http.StatusForbidden, apiError{err.Error(), "privilege"})
	default:
		log.Printf("checking a session: %v", err)
		writeJSON(w, http.StatusBadGateway, apiError{"Could not check your session with vCenter: " + err.Error(), ""})
	}
	return identity.User{}, false
}

type sessionInfo struct {
	User     string     `json:"user"`
	FullName string     `json:"fullName,omitempty"`
	SignedIn bool       `json:"signedIn"`
	Expires  *time.Time `json:"expires,omitempty"`
	Pod      string     `json:"pod"`
	Version  string     `json:"version"`
}

func (a *App) info(u identity.User) sessionInfo {
	s := sessionInfo{User: u.Name, FullName: u.FullName, Pod: toolbox.PodName(u.Name), Version: a.Version}
	if t, ok := a.Store.Get(u.Name); ok {
		s.SignedIn, s.Expires = true, &t.Expires
	}
	return s
}

func (a *App) session(w http.ResponseWriter, r *http.Request) {
	if u, ok := a.user(w, r); ok {
		writeJSON(w, http.StatusOK, a.info(u))
	}
}

// signin takes the user's password, base64-encoded, so that it decodes straight into a byte slice
// that is cleared after use, with the request body. It is never logged or stored.
func (a *App) signin(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<10))
	defer clear(body)
	var in struct {
		Password []byte `json:"password"`
	}
	if err != nil || json.Unmarshal(body, &in) != nil || len(in.Password) == 0 {
		writeJSON(w, http.StatusBadRequest, apiError{"No password.", ""})
		return
	}
	defer clear(in.Password)
	u, ok := a.user(w, r)
	if !ok {
		return
	}
	done, allowed := a.Store.Attempt(u.Name)
	if !allowed {
		writeJSON(w, http.StatusTooManyRequests, apiError{"Too many failed sign-ins: wait five minutes.", ""})
		return
	}
	t, err := a.WCP.Login(r.Context(), u.Name, in.Password)
	done(errors.Is(err, wcp.ErrUnauthorized))
	switch {
	case errors.Is(err, wcp.ErrUnauthorized):
		log.Printf("sign-in refused for %s", u.Name)
		writeJSON(w, http.StatusUnauthorized, apiError{"The Supervisor refused the password for " + u.Name + ".", "signin"})
		return
	case err != nil:
		log.Printf("sign-in for %s: %v", u.Name, err)
		writeJSON(w, http.StatusBadGateway, apiError{err.Error(), ""})
		return
	case !identity.SameUser(t.Subject, u.Name):
		log.Printf("sign-in for %s returned a token for %s", u.Name, t.Subject)
		writeJSON(w, http.StatusForbidden, apiError{"The Supervisor signed you in as " + t.Subject + ", not " + u.Name + ".", ""})
		return
	}
	a.Store.Put(u.Name, t)
	log.Printf("signed in %s until %s", u.Name, t.Expires.UTC().Format(time.RFC3339))
	writeJSON(w, http.StatusOK, a.info(u))
}

// signout forgets the user's tokens, here and in their toolbox pod, and ends their open terminals.
// Programs still running in the pod keep what they read already, until they exit; the shell cannot
// open a new terminal connection without a new sign-in.
func (a *App) signout(w http.ResponseWriter, r *http.Request) {
	u, ok := a.user(w, r)
	if !ok {
		return
	}
	if err := a.signOut(r.Context(), u.Name, "You signed out: sign in again."); err != nil {
		log.Printf("signed out %s, but could not remove the tokens from the toolbox pod: %v", u.Name, err)
		writeJSON(w, http.StatusBadGateway, apiError{"Signed out, but your toolbox pod still holds your tokens: " +
			err.Error() + ". The server keeps trying to remove them; Delete toolbox removes them now.", ""})
		return
	}
	log.Printf("signed out %s", u.Name)
	writeJSON(w, http.StatusOK, a.info(u))
}

func (a *App) ticket(w http.ResponseWriter, r *http.Request) {
	u, ok := a.user(w, r)
	if !ok {
		return
	}
	if _, ok := a.Store.Get(u.Name); !ok {
		writeJSON(w, http.StatusUnauthorized, apiError{"Sign in to open a terminal.", "signin"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ticket": a.Store.Ticket(u.Name)})
}

func (a *App) deleteToolbox(w http.ResponseWriter, r *http.Request) {
	u, ok := a.user(w, r)
	if !ok {
		return
	}
	if err := a.Toolbox.Delete(r.Context(), u.Name); err != nil {
		writeJSON(w, http.StatusBadGateway, apiError{"Could not delete your toolbox pod: " + err.Error(), ""})
		return
	}
	a.Store.SetSetup(u.Name, tokens.Setup{})
	log.Printf("deleted the toolbox pod of %s", u.Name)
	writeJSON(w, http.StatusOK, a.info(u))
}

// message is what the server tells the page over the terminal connection, in text frames. Binary
// frames carry the terminal's bytes, both ways.
type message struct {
	// progress: a step, shown until the next; notice: a warning the page keeps showing while
	// connected; open; exit; ping.
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	Code string `json:"code,omitempty"` // with exit: "signin" when the sign-in has expired
}

func send(ws *websocket.Conn, m message) error {
	b, _ := json.Marshal(m)
	return websocket.Message.Send(ws, string(b))
}

// terminal is one terminal connection: ?ticket=&rows=&cols=. It makes sure the user's toolbox pod
// runs and holds the user's current tokens, then relays the shell.
func (a *App) terminal(ws *websocket.Conn) {
	defer ws.Close()
	// The server's read timeout is for requests; a terminal stays open, kept alive by relay.
	ws.SetDeadline(time.Time{})
	ws.PayloadType = websocket.BinaryFrame
	q := ws.Request().URL.Query()
	name, ok := a.Store.Redeem(q.Get("ticket"))
	if !ok {
		send(ws, message{Type: "exit", Text: "This connection has expired: reconnect."})
		return
	}
	tok, ok := a.Store.Get(name)
	if !ok {
		send(ws, message{Type: "exit", Text: "Your sign-in has expired: sign in again.", Code: "signin"})
		return
	}
	a.Store.Touch(name)
	ctx, cancel := context.WithCancel(ws.Request().Context())
	defer cancel()
	progress := func(s string) { send(ws, message{Type: "progress", Text: s}) }
	notice := func(s string) { send(ws, message{Type: "notice", Text: s}) }
	pod, err := a.Toolbox.Ensure(ctx, name, progress)
	if err != nil {
		log.Printf("terminal for %s: %v", name, err)
		send(ws, message{Type: "exit", Text: err.Error()})
		return
	}
	if pod.Outdated {
		// Only a pod of the current image gets the user's tokens. This one is kept, so that the
		// user does not lose its files and shell without being asked, and opens without them.
		notice("Your toolbox pod runs an earlier toolbox image. It was kept, with your files and shell, " +
			"but it gets none of your tokens, so kubectl cannot reach your vSphere Namespaces or clusters from it. " +
			"Delete toolbox, then Reconnect, to move to the current image (the pod's files and shell are lost).")
	}
	st := a.Store.Setup(name)
	if !pod.Outdated && (st.PodUID != pod.UID || st.Session != tokens.Digest(tok.Value) || time.Since(st.Written) > a.Refresh) {
		progress("Signing your toolbox in to your vSphere Namespaces and VKS clusters.")
		// What the pod has already, which a discovery that fails in part keeps.
		var prev *toolbox.Access
		if st.PodUID == pod.UID {
			prev = &st.Access
		}
		access, complete := a.access(ctx, tok, prev, notice)
		files, err := toolbox.Files(access)
		if err == nil {
			err = a.setup(ctx, name, tok, pod, files, access, complete)
		}
		if errors.Is(err, errSignedOut) {
			send(ws, message{Type: "exit", Text: "You signed out: sign in again.", Code: "signin"})
			return
		}
		if err != nil {
			log.Printf("terminal for %s: %v", name, err)
			send(ws, message{Type: "exit", Text: err.Error()})
			return
		}
		progress(fmt.Sprintf("kubectl contexts: supervisor, %d vSphere Namespace(s), %d VKS cluster(s); valid until %s.",
			len(access.Namespaces), len(access.Clusters), tok.Expires.Format("15:04 MST")))
	}
	rows, _ := strconv.Atoi(q.Get("rows"))
	cols, _ := strconv.Atoi(q.Get("cols"))
	shell, err := a.Toolbox.Shell(ctx, name, pod.Name, rows, cols)
	if err != nil {
		log.Printf("terminal for %s: %v", name, err)
		send(ws, message{Type: "exit", Text: err.Error()})
		return
	}
	defer shell.Close()
	// Signing out ends this connection. Tracked before the check, so that a sign-out cannot fall
	// between the two unseen.
	untrack := a.Store.Track(name, func(why string) {
		send(ws, message{Type: "exit", Text: why, Code: "signin"})
		ws.Close()
		shell.Close()
	})
	defer untrack()
	if _, ok := a.Store.Get(name); !ok {
		send(ws, message{Type: "exit", Text: "Your sign-in has ended: sign in again.", Code: "signin"})
		return
	}
	log.Printf("terminal for %s: connected to pod %s", name, pod.Name)
	send(ws, message{Type: "open"})
	reason := relay(ws, shell, func() { a.Store.Touch(name) })
	log.Printf("terminal for %s: %s", name, reason)
}

// errSignedOut: the user signed out while their pod was being set up.
var errSignedOut = errors.New("signed out")

// setup writes the user's tokens into their toolbox pod, unless the user has signed out (or
// signed in again) since tok was read: errSignedOut. It holds the pod against a sign-out while it
// writes (see tokens.Store.LockPod).
func (a *App) setup(ctx context.Context, name string, tok wcp.Token, pod toolbox.PodInfo, files []toolbox.File,
	access toolbox.Access, complete bool) error {
	unlock := a.Store.LockPod(name)
	defer unlock()
	if cur, ok := a.Store.Get(name); !ok || cur.Value != tok.Value {
		return errSignedOut
	}
	if err := a.Toolbox.Setup(ctx, pod, files); err != nil {
		return err
	}
	written := time.Now()
	if !complete {
		// Not a setup to stand by: the next connection tries again.
		written = time.Time{}
	}
	// A sign-out does not wait for the pod (see signOut) to forget the token: one that came while
	// the pod was being written has dropped it already, and waits for this to unlock before it
	// wipes the pod. Recording the setup now would keep what the sign-out forgot.
	if !a.Store.CommitSetup(name, tok.Value, tokens.Setup{PodUID: pod.UID, Written: written, Access: access.WithoutTokens()}) {
		return errSignedOut
	}
	return nil
}

// relay copies the terminal both ways until either side ends, and returns why it ended. Every 30
// seconds it sends both sides something that types nothing, so that no proxy idles the
// connection out. typed is called for each keystroke (or paste) from the page.
func relay(page, shell *websocket.Conn, typed func()) string {
	done := make(chan string, 2)
	go func() {
		for {
			var msg []byte
			if err := websocket.Message.Receive(shell, &msg); err != nil {
				done <- "the connection to the toolbox pod ended"
				return
			}
			if len(msg) == 0 {
				continue
			}
			switch msg[0] {
			case kube.Stdout, kube.Stderr:
				if len(msg) > 1 {
					if err := websocket.Message.Send(page, msg[1:]); err != nil {
						done <- "the page went away"
						return
					}
				}
			case kube.Status:
				text := "The shell ended."
				if err := kube.ExecStatus(msg[1:]); err != nil {
					text = "The shell ended: " + err.Error()
				}
				send(page, message{Type: "exit", Text: text})
				done <- strings.ToLower(text[:1]) + text[1:]
				return
			}
		}
	}()
	go func() {
		for {
			var msg []byte
			if err := websocket.Message.Receive(page, &msg); err != nil {
				done <- "the page closed the connection"
				return
			}
			if len(msg) == 0 {
				continue // the page's keepalive
			}
			typed()
			if err := websocket.Message.Send(shell, append([]byte{kube.Stdin}, msg...)); err != nil {
				done <- "the connection to the toolbox pod ended"
				return
			}
		}
	}()
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case why := <-done:
			if strings.HasPrefix(why, "the connection to the toolbox pod") {
				send(page, message{Type: "exit", Text: "The connection to your toolbox pod ended."})
			}
			page.Close()
			shell.Close()
			return why
		case <-tick.C:
			websocket.Message.Send(shell, []byte{kube.Stdin})
			send(page, message{Type: "ping"})
		}
	}
}

// access finds what the user can reach, with the user's own token: the vSphere Namespaces the
// Supervisor lists for the user, and the VKS clusters in them, with a token for each.
//
// Only an answer drops a context: a vSphere Namespace the list leaves out, or one whose clusters
// the user may not list (403) or that has none (404). What cannot be read this time (an error, a
// timeout) is not taken to be gone: the vSphere Namespaces and clusters in PREV (what the pod was
// given last, or nil) that could not be read are kept, with the tokens the pod has for them.
// complete is false if anything could not be read; notice tells the user what.
func (a *App) access(ctx context.Context, sv wcp.Token, prev *toolbox.Access, notice func(string)) (acc toolbox.Access, complete bool) {
	acc = toolbox.Access{Supervisor: toolbox.Endpoint{Server: a.Kube.Base(), CA: a.Kube.CA(), Token: sv.Value}}
	kept := func(c toolbox.Cluster) toolbox.Cluster {
		c.Token, c.KeepToken = "", true
		return c
	}
	all, err := a.WCP.Namespaces(ctx, sv)
	if err != nil {
		if prev == nil || len(prev.Namespaces) == 0 {
			notice("Could not list your vSphere Namespaces (" + err.Error() + "): kubectl has only the supervisor context for now. Reconnect to try again.")
			return acc, false
		}
		notice("Could not list your vSphere Namespaces (" + err.Error() + "): kept the contexts kubectl had. Reconnect to try again.")
		acc.Namespaces = append(acc.Namespaces, prev.Namespaces...)
		for _, c := range prev.Clusters {
			acc.Clusters = append(acc.Clusters, kept(c))
		}
		return acc, false
	}
	for _, ns := range all {
		if !systemNamespace(ns) {
			acc.Namespaces = append(acc.Namespaces, ns)
		}
	}
	sort.Strings(acc.Namespaces)
	previous := map[string]toolbox.Cluster{}
	if prev != nil {
		for _, c := range prev.Clusters {
			previous[c.Namespace+"/"+c.Name] = c
		}
	}
	user := a.Kube.As(sv.Value)
	type ref struct{ ns, name string }
	var (
		mu     sync.Mutex
		refs   []ref
		notes  []string
		failed []string // vSphere Namespaces whose clusters could not be listed
	)
	parallel(acc.Namespaces, 4, func(ns string) {
		var list struct {
			Items []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
			} `json:"items"`
		}
		err := user.Do(ctx, "GET", "/apis/cluster.x-k8s.io/v1beta1/namespaces/"+url.PathEscape(ns)+"/clusters", nil, &list)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			if !kube.IsNotFound(err) && !isForbidden(err) {
				notes = append(notes, fmt.Sprintf("Could not list the clusters in %s: %v", ns, err))
				failed = append(failed, ns)
			}
			return
		}
		for _, c := range list.Items {
			refs = append(refs, ref{ns, c.Metadata.Name})
		}
	})
	for _, ns := range failed {
		for _, c := range previous {
			if c.Namespace == ns {
				acc.Clusters = append(acc.Clusters, kept(c))
			}
		}
	}
	parallel(refs, 4, func(r ref) {
		c, err := a.WCP.Cluster(ctx, sv, r.ns, r.name)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			notes = append(notes, fmt.Sprintf("Cluster %s/%s: %v", r.ns, r.name, err))
			if p, ok := previous[r.ns+"/"+r.name]; ok {
				acc.Clusters = append(acc.Clusters, kept(p))
			}
			return
		}
		acc.Clusters = append(acc.Clusters, toolbox.Cluster{Namespace: r.ns, Name: r.name,
			Endpoint: toolbox.Endpoint{Server: c.Server, CA: c.CA, Token: c.Token.Value}})
	})
	if len(notes) == 0 {
		return acc, true
	}
	sort.Strings(notes)
	how := "kubectl has no context for them for now"
	if prev != nil {
		how = "kept any contexts kubectl had for them"
	}
	notice(strings.Join(notes, "; ") + ". " + strings.ToUpper(how[:1]) + how[1:] + ". Reconnect to try again.")
	return acc, false
}

// systemNamespace reports whether a vSphere Namespace is one VCF runs its own services in.
func systemNamespace(ns string) bool {
	for _, p := range []string{"svc-", "vmware-system-", "kube-"} {
		if strings.HasPrefix(ns, p) {
			return true
		}
	}
	return false
}

func isForbidden(err error) bool {
	var se *kube.StatusError
	return errors.As(err, &se) && se.Code == http.StatusForbidden
}

func parallel[T any](items []T, n int, f func(T)) {
	sem := make(chan struct{}, n)
	var wg sync.WaitGroup
	for _, it := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			f(it)
		}()
	}
	wg.Wait()
}
