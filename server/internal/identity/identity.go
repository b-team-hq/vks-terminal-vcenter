// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package identity finds out who is signed in to the vSphere Client. The page passes the user's
// vSphere Client session token; the server turns it into a vCenter session of its own (a clone
// ticket, then SessionManager.CloneSession), reads the user and checks a privilege, and logs that
// session out. The token is used for that and kept nowhere.
package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

// Release is the vSphere API release of the VI/JSON calls: the oldest with VI/JSON (vCenter 8.0
// Update 1), so newer vCenters answer them too.
const Release = "8.0.1.0"

// ErrSession means vCenter did not accept the session token: the user's vSphere Client session has
// ended, or the token is not one.
var ErrSession = errors.New("vCenter did not accept the vSphere Client session; reload the page")

// PrivilegeError means the user lacks the privilege the terminal requires.
type PrivilegeError struct{ User, Privilege string }

func (e *PrivilegeError) Error() string {
	return fmt.Sprintf("%s does not have the %s privilege in vCenter, which VKS Terminal requires", e.User, e.Privilege)
}

// User is a signed-in vSphere Client user.
type User struct {
	// Name is the user as user@domain, the form the Supervisor's tokens name.
	Name     string `json:"name"`
	FullName string `json:"fullName,omitempty"`
}

// MaxChecks is how many checks may talk to vCenter at once: anyone who reaches the server can
// send a made-up session token, and each check costs vCenter several calls.
const MaxChecks = 16

// Checker checks vSphere Client sessions against one vCenter.
type Checker struct {
	host   string
	client *http.Client
	checks chan struct{} // MaxChecks slots

	mu      sync.Mutex
	content *serviceContent
}

type moref struct {
	TypeName string `json:"_typeName"`
	Type     string `json:"type"`
	Value    string `json:"value"`
}

type serviceContent struct {
	About struct {
		InstanceUUID string `json:"instanceUuid"`
	} `json:"about"`
	RootFolder moref `json:"rootFolder"`
}

// New returns a Checker for the vCenter named host, reached with client.
func New(host string, client *http.Client) *Checker {
	return &Checker{host: host, client: client, checks: make(chan struct{}, MaxChecks)}
}

// Check returns the user whose vSphere Client session token this is, if the user holds privilege
// on vCenter's root folder. It waits while MaxChecks others talk to vCenter.
func (c *Checker) Check(ctx context.Context, sessionToken, privilege string) (user User, err error) {
	err = c.as(ctx, sessionToken, func(sc *serviceContent, session string, body []byte) error {
		user, err = c.check(ctx, sc, session, body, privilege)
		return err
	})
	return user, err
}

// as calls f with a vCenter session of the server's own, cloned from the user's vSphere Client
// session, and vCenter's description of it (a UserSession, in JSON). It logs the clone out after.
func (c *Checker) as(ctx context.Context, sessionToken string, f func(sc *serviceContent, session string, described []byte) error) error {
	if sessionToken == "" || len(sessionToken) > 4096 {
		return ErrSession
	}
	select {
	case c.checks <- struct{}{}:
		defer func() { <-c.checks }()
	case <-ctx.Done():
		return ctx.Err()
	}
	sc, err := c.serviceContent(ctx)
	if err != nil {
		return err
	}
	ticket, err := c.cloneTicket(ctx, sessionToken, sc.About.InstanceUUID)
	if err != nil {
		return err
	}
	resp, body, err := c.vim(ctx, "/SessionManager/SessionManager/CloneSession", "", map[string]string{"cloneTicket": ticket})
	if err != nil {
		return fmt.Errorf("vCenter CloneSession: %w", err)
	}
	session := resp.Header.Get("vmware-api-session-id")
	if session == "" {
		return errors.New("vCenter CloneSession returned no session")
	}
	defer func() {
		// A fresh context: the session must be logged out even when ctx has ended.
		_, _, _ = c.vim(context.WithoutCancel(ctx), "/SessionManager/SessionManager/Logout", session, nil)
	}()
	return f(sc, session, body)
}

func (c *Checker) check(ctx context.Context, sc *serviceContent, session string, body []byte, privilege string) (User, error) {
	var us struct {
		Key      string `json:"key"`
		UserName string `json:"userName"`
		FullName string `json:"fullName"`
	}
	if json.Unmarshal(body, &us) != nil || us.UserName == "" {
		return User{}, errors.New("vCenter CloneSession returned no user")
	}
	user := User{Name: Principal(us.UserName), FullName: us.FullName}
	_, body, err := c.vim(ctx, "/AuthorizationManager/AuthorizationManager/HasPrivilegeOnEntity", session, map[string]any{
		"entity": sc.RootFolder, "sessionId": us.Key, "privId": []string{privilege},
	})
	var fault *faultError
	if errors.As(err, &fault) && fault.Type == "NoPermission" {
		// vCenter answers the question only for a user who may see the entity (System.View, which
		// every role but "No access" holds). One with no role on the root folder gets this fault
		// in place of an answer, and so does not hold the privilege there.
		return user, &PrivilegeError{User: user.Name, Privilege: privilege}
	}
	if err != nil {
		return User{}, fmt.Errorf("vCenter HasPrivilegeOnEntity: %w", err)
	}
	var has []bool
	if json.Unmarshal(body, &has) != nil || len(has) != 1 {
		return User{}, fmt.Errorf("vCenter HasPrivilegeOnEntity: unexpected answer %.100q", body)
	}
	if !has[0] {
		return user, &PrivilegeError{User: user.Name, Privilege: privilege}
	}
	return user, nil
}

// Namespaces lists the vSphere Namespaces that the user of a vSphere Client session may use on the
// Supervisor whose API endpoint is supervisor (host or host:port). vCenter lists those of all its
// Supervisors, each with its Supervisor's endpoint, and needs the Namespaces.ListAccess privilege.
func (c *Checker) Namespaces(ctx context.Context, sessionToken, supervisor string) (names []string, err error) {
	err = c.as(ctx, sessionToken, func(_ *serviceContent, session string, _ []byte) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+c.host+"/api/vcenter/namespaces-user/namespaces", nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("vmware-api-session-id", session)
		resp, err := c.client.Do(req)
		if err != nil {
			return fmt.Errorf("vCenter namespaces: %w", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("vCenter namespaces: HTTP %d", resp.StatusCode)
		}
		var list []struct {
			Namespace  string `json:"namespace"`
			MasterHost string `json:"master_host"`
		}
		if err := json.Unmarshal(body, &list); err != nil {
			return fmt.Errorf("vCenter namespaces: %w", err)
		}
		for _, n := range list {
			if n.Namespace != "" && strings.EqualFold(hostOf(n.MasterHost), hostOf(supervisor)) {
				names = append(names, n.Namespace)
			}
		}
		return nil
	})
	return names, err
}

// hostOf is the host of an address that may have a port.
func hostOf(address string) string {
	if host, _, err := net.SplitHostPort(address); err == nil {
		return host
	}
	return address
}

// Principal turns vCenter's DOMAIN\user into user@domain, with the domain in lower case, as the
// Supervisor's tokens name users. A name without a backslash is returned as it is.
func Principal(vimUserName string) string {
	domain, user, ok := strings.Cut(vimUserName, `\`)
	if !ok {
		return vimUserName
	}
	return user + "@" + strings.ToLower(domain)
}

// SameUser reports whether two user@domain names are the same user: SSO compares them without
// regard to case.
func SameUser(a, b string) bool { return strings.EqualFold(a, b) }

func (c *Checker) serviceContent(ctx context.Context) (*serviceContent, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.content != nil {
		return c.content, nil
	}
	_, body, err := c.vim(ctx, "/ServiceInstance/ServiceInstance/content", "", nil)
	if err != nil {
		return nil, fmt.Errorf("vCenter ServiceInstance: %w", err)
	}
	var sc serviceContent
	if err := json.Unmarshal(body, &sc); err != nil || sc.RootFolder.Value == "" {
		return nil, errors.New("vCenter ServiceInstance: no root folder in the answer")
	}
	c.content = &sc
	return &sc, nil
}

func (c *Checker) cloneTicket(ctx context.Context, sessionToken, vcGUID string) (string, error) {
	b, _ := json.Marshal(map[string]string{"vc_guid": vcGUID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+c.host+"/api/ui/vcenter/session/clone-ticket", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("vmware-api-session-id", sessionToken)
	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("vCenter clone ticket: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return "", ErrSession
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("vCenter clone ticket: HTTP %d", resp.StatusCode)
	}
	var t struct {
		Ticket string `json:"session_clone_ticket"`
	}
	if json.Unmarshal(body, &t) != nil || t.Ticket == "" {
		return "", errors.New("vCenter clone ticket: no ticket in the answer")
	}
	return t.Ticket, nil
}

// vim makes a VI/JSON call. Error messages hold vCenter's fault, never a token.
func (c *Checker) vim(ctx context.Context, path, session string, body any) (*http.Response, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		rd = bytes.NewReader(b)
	}
	method := http.MethodPost
	if body == nil && session == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+c.host+"/sdk/vim25/"+Release+path, rd)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if session != "" {
		req.Header.Set("vmware-api-session-id", session)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var fault struct {
			Type    string `json:"_typeName"`
			Message string `json:"faultMessage"`
		}
		_ = json.Unmarshal(b, &fault)
		return resp, b, &faultError{Status: resp.StatusCode, Type: fault.Type}
	}
	return resp, b, nil
}

// faultError is vCenter's refusal of a VI/JSON call: the HTTP status and the fault's type.
type faultError struct {
	Status int
	Type   string
}

func (e *faultError) Error() string { return fmt.Sprintf("HTTP %d %s", e.Status, e.Type) }
