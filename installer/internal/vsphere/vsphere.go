// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package vsphere is vCenter as VKS Terminal's installers use it: its REST API, and VI/JSON for
// what only that has. The user name and password go to vCenter's sign-in and nowhere else here;
// the sessions they give stay in memory, and Logout ends them.
package vsphere

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/doc"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/trust"
)

// The largest answer read from vCenter.
const maxAnswer = 64 << 20

// Client is a vCenter, and the sessions of one user in it.
type Client struct {
	// Host is vCenter's address, as its certificate names it, with its port if that is not 443.
	Host string
	// HTTP connects to it, verifying its certificate.
	HTTP *http.Client
	// Wait waits between tries.
	Wait func(time.Duration)

	mu         sync.Mutex
	session    string // REST
	vimSession string // VI/JSON
	vim        string // VI/JSON's release, such as 9.0.0.0
}

// Answer is what vCenter answered.
type Answer struct {
	Code int
	Body []byte
}

// OK is whether the answer is a success: 2xx.
func (a Answer) OK() bool { return a.Code/100 == 2 }

// Head is the first n bytes of the answer's body, for an error.
func (a Answer) Head(n int) string {
	if len(a.Body) > n {
		return string(a.Body[:n])
	}
	return string(a.Body)
}

// Why is an answer that is not a success, for an error, in one line: its HTTP code, then the
// message in its body if vCenter gave one, and the start of the body if not.
func (a Answer) Why() string {
	text := string(a.Body)
	if value, ok := doc.Parse(a.Body); ok {
		if message, ok := message(value); ok {
			text = message
		}
	}
	if len(text) > 300 {
		text = text[:300]
	}
	text = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, text)
	return strings.TrimSpace(fmt.Sprintf("HTTP %03d %s", a.Code, strings.ToValidUTF8(text, "")))
}

// message is the message of an answer that is not a success: the first of vCenter's messages, or
// what else says why. ok is false for an answer that has none, which is then shown as it came.
func message(value any) (text string, ok bool) {
	object, isObject := value.(map[string]any)
	if !isObject {
		return "", value == nil
	}
	candidates := []any{doc.At(object, "messages", 0, "default_message"),
		object["message"], object["error_description"], object["error_type"], object["error"]}
	for _, candidate := range candidates {
		if text, isText := candidate.(string); isText && text != "" {
			return text, true
		}
	}
	// An object that says none of that, and holds something else, is shown as it came.
	for key := range object {
		switch key {
		case "messages", "message", "error_description", "error_type", "error":
		default:
			return "", false
		}
	}
	return "", true
}

// tokenOK is whether a token from an answer can go into a header.
var tokenOK = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]+$`).MatchString

// Basic is the Authorization header that signs user in with password. A Supervisor's sign-in
// takes it too.
func Basic(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

// TokenOK is whether a token from an answer can go into a header.
func TokenOK(token string) bool { return tokenOK(token) }

// unreachable is the error for a call that got no answer.
func (c *Client) unreachable(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	return fmt.Errorf("could not reach vCenter at %s: %v", c.Host, err)
}

func (c *Client) do(ctx context.Context, method, address string, body any, header func(http.Header)) (Answer, http.Header, error) {
	var sent []byte
	if body != nil {
		var err error
		if sent, err = json.Marshal(body); err != nil {
			return Answer{}, nil, err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(sent))
	if err != nil {
		return Answer{}, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if header != nil {
		header(request.Header)
	}
	answer, err := c.HTTP.Do(request)
	if err != nil {
		return Answer{}, nil, err
	}
	text, err := trust.Read(answer, maxAnswer)
	if err != nil {
		return Answer{}, nil, err
	}
	return Answer{answer.StatusCode, text}, answer.Header, nil
}

// API calls vCenter's REST API: path is what follows /api, and body, if any, goes as JSON. The
// error is for a call that got no answer; an answer that is not a success is the caller's to read.
func (c *Client) API(ctx context.Context, method, path string, body any) (Answer, error) {
	c.mu.Lock()
	session := c.session
	c.mu.Unlock()
	answer, _, err := c.do(ctx, method, "https://"+c.Host+"/api"+path, body, func(h http.Header) {
		h.Set("vmware-api-session-id", session)
	})
	if err != nil {
		return Answer{}, c.unreachable(err)
	}
	return answer, nil
}

// Exists is whether vCenter has path: yes on a success, no on a 404. A 429 or a 5xx is tried
// again for two minutes; that or any other answer is then an error, because an error is not proof
// that something is gone, and what a caller does next (deleting pods, keys and services) must not
// run on a guess. The answer is the success's.
func (c *Client) Exists(ctx context.Context, path string) (bool, Answer, error) {
	var answer Answer
	// Two minutes by the clock too: an answer that is slow to come counts against them.
	end := time.Now().Add(2 * time.Minute)
	for try := 1; ; try++ {
		var err error
		if answer, err = c.API(ctx, http.MethodGet, path, nil); err != nil {
			return false, answer, err
		}
		if answer.OK() {
			return true, answer, nil
		}
		if answer.Code == http.StatusNotFound {
			return false, answer, nil
		}
		if (answer.Code != http.StatusTooManyRequests && answer.Code/100 != 5) || try == 12 || !time.Now().Before(end) {
			break
		}
		c.Wait(10 * time.Second)
	}
	return false, answer, fmt.Errorf("could not tell whether %s is there: vCenter answered %s", path, answer.Why())
}

// VIM calls a method of object (such as ExtensionManager, whose type and ID are that) over
// VI/JSON, and gives its answer's body. An answer that is not a success is an error.
func (c *Client) VIM(ctx context.Context, object, method string, body any) ([]byte, error) {
	c.mu.Lock()
	session, release := c.vimSession, c.vim
	c.mu.Unlock()
	if body == nil {
		body = struct{}{}
	}
	address := fmt.Sprintf("https://%s/sdk/vim25/%s/%s/%s/%s", c.Host, release, object, object, method)
	answer, _, err := c.do(ctx, http.MethodPost, address, body, func(h http.Header) {
		h.Set("vmware-api-session-id", session)
	})
	if err != nil {
		return nil, c.unreachable(err)
	}
	if !answer.OK() {
		return nil, fmt.Errorf("vCenter refused %s: %s", method, answer.Why())
	}
	return answer.Body, nil
}

var vimRelease = regexp.MustCompile(`<version>([0-9.]*)</version>`)

// Login signs user in to vCenter's REST API and to VI/JSON.
func (c *Client) Login(ctx context.Context, user, password string) error {
	base := "https://" + c.Host
	// VI/JSON at vCenter's own API release: older releases lack ExtensionServerInfo.serverCertificate.
	versions, _, err := c.do(ctx, http.MethodGet, base+"/sdk/vimServiceVersions.xml", nil, nil)
	if err != nil {
		return c.unreachable(err)
	}
	found := vimRelease.FindSubmatch(versions.Body)
	if found == nil || len(found[1]) == 0 {
		return fmt.Errorf("vCenter at %s did not give its API release", c.Host)
	}
	release := string(found[1])

	answer, _, err := c.do(ctx, http.MethodPost, base+"/api/session", nil, func(h http.Header) {
		h.Del("Content-Type")
		h.Set("Authorization", Basic(user, password))
	})
	if err != nil {
		return fmt.Errorf("could not sign in to vCenter at %s: %v", c.Host, c.unreachable(err))
	}
	value, ok := doc.Parse(answer.Body)
	if !ok {
		return fmt.Errorf("could not sign in to vCenter at %s", c.Host)
	}
	session, _ := value.(string)
	if session == "" {
		return errors.New("vCenter did not accept the user name or password")
	}
	if !tokenOK(session) {
		return errors.New("no session in vCenter's reply")
	}
	c.mu.Lock()
	c.session, c.vim = session, release
	c.mu.Unlock()

	// VI/JSON gives its session in a header.
	_, header, err := c.do(ctx, http.MethodPost, base+"/sdk/vim25/"+release+"/SessionManager/SessionManager/Login",
		map[string]string{"userName": user, "password": password}, nil)
	if err != nil {
		return fmt.Errorf("vCenter VI/JSON sign-in failed: %v", c.unreachable(err))
	}
	vimSession := header.Get("vmware-api-session-id")
	if !tokenOK(vimSession) {
		return errors.New("vCenter VI/JSON sign-in returned no session")
	}
	c.mu.Lock()
	c.vimSession = vimSession
	c.mu.Unlock()
	return nil
}

// Logout ends the sessions Login made, if any. It takes half a minute at most for each, and
// whatever ends the run may call it: more than once, and while a call is under way.
func (c *Client) Logout() {
	c.mu.Lock()
	session, vimSession, release := c.session, c.vimSession, c.vim
	c.session, c.vimSession = "", ""
	c.mu.Unlock()
	end := func(method, address, id string) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _, _ = c.do(ctx, method, address, nil, func(h http.Header) { h.Set("vmware-api-session-id", id) })
	}
	if vimSession != "" {
		end(http.MethodPost, "https://"+c.Host+"/sdk/vim25/"+release+"/SessionManager/SessionManager/Logout", vimSession)
	}
	if session != "" {
		end(http.MethodDelete, "https://"+c.Host+"/api/session", session)
	}
}

// Supervisor is a Supervisor of this vCenter.
type Supervisor struct {
	ID, Name string
	// Endpoint is the address of its API, with its port if that is not 443; empty until it has one.
	Endpoint string
}

// Supervisors lists vCenter's Supervisors.
func (c *Client) Supervisors(ctx context.Context) ([]Supervisor, error) {
	answer, err := c.API(ctx, http.MethodGet, "/vcenter/namespace-management/supervisors/summaries", nil)
	if err != nil {
		return nil, err
	}
	if !answer.OK() {
		return nil, fmt.Errorf("vCenter lists no Supervisors: %s", answer.Why())
	}
	value, ok := doc.Parse(answer.Body)
	items, isList := doc.At(value, "items").([]any)
	if !ok || !isList {
		return nil, fmt.Errorf("vCenter's list of Supervisors is not one this installer knows: %s", answer.Head(300))
	}
	all := make([]Supervisor, 0, len(items))
	for _, item := range items {
		all = append(all, Supervisor{
			ID:       doc.Text(doc.At(item, "supervisor")),
			Name:     doc.Text(doc.At(item, "info", "name")),
			Endpoint: doc.Text(doc.At(item, "info", "APIEndpoint")),
		})
	}
	return all, nil
}

// TrustedRoots is vCenter's trusted root certificates, as PEM text: what verifies a Supervisor's
// API endpoint. A chain that vCenter lists but does not give is left out; none at all is an error.
func (c *Client) TrustedRoots(ctx context.Context) (string, error) {
	const chains = "/vcenter/certificate-management/vcenter/trusted-root-chains"
	list, err := c.API(ctx, http.MethodGet, chains, nil)
	if err != nil {
		return "", err
	}
	var roots strings.Builder
	value, _ := doc.Parse(list.Body)
	for _, item := range doc.List(value) {
		id := doc.Text(doc.At(item, "chain"))
		if id == "" {
			continue
		}
		chain, err := c.API(ctx, http.MethodGet, chains+"/"+url.PathEscape(id), nil)
		if err != nil {
			return "", err
		}
		value, _ := doc.Parse(chain.Body)
		for _, certificate := range doc.List(doc.At(value, "cert_chain", "cert_chain")) {
			if text := doc.Text(certificate); text != "" {
				roots.WriteString(text + "\n")
			}
		}
	}
	if !strings.Contains(roots.String(), "BEGIN CERTIFICATE") {
		return "", errors.New("vCenter returned no trusted root certificates")
	}
	return roots.String(), nil
}
