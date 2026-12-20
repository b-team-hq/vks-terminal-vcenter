// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package wcp signs users in to the Supervisor and its VKS clusters, as kubectl vsphere login does:
// the Supervisor's /wcp/login takes the user's password and returns the user's Supervisor token or,
// if the request names a VKS cluster, the user's token for that.
//
// Every call takes the password. The login service would take the Supervisor token in its place,
// but only for some minutes, and only in the one of its pods (it has one on each control plane
// node) that signed the user in: the others do not know the sign-in.
package wcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// ErrUnauthorized means the Supervisor refused the password (Login only).
var ErrUnauthorized = errors.New("the Supervisor refused the user name and password")

// Token is a user's Supervisor or VKS cluster token: a JWT that vCenter issued.
type Token struct {
	Value   string
	Subject string    // user@domain
	Expires time.Time // when the token stops working
}

// Cluster is a user's access to a VKS cluster.
type Cluster struct {
	Token  Token
	Server string // https://address:port
	CA     []byte // PEM
}

// Client talks to one Supervisor's /wcp endpoints.
type Client struct {
	base string
	http *http.Client
}

// New returns a Client for the Supervisor endpoint (host or host:port), reached with client.
func New(endpoint string, client *http.Client) *Client {
	return &Client{base: "https://" + endpoint, http: client}
}

// StatusError is an answer other than 2xx from the Supervisor's login service.
type StatusError struct {
	Path   string
	Code   int
	Answer string // its first line
}

func (e *StatusError) Error() string {
	return strings.TrimSpace(fmt.Sprintf("the Supervisor's %s answered HTTP %d %s", e.Path, e.Code, e.Answer))
}

// Login signs user in with password and returns the user's Supervisor token.
func (c *Client) Login(ctx context.Context, user string, password []byte) (Token, error) {
	var answer loginAnswer
	err := c.do(ctx, http.MethodPost, "/wcp/login", user, password, nil, &answer)
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusUnauthorized {
		return Token{}, fmt.Errorf("%w (%s)", ErrUnauthorized, se)
	}
	if err != nil {
		return Token{}, err
	}
	return Parse(answer.SessionID)
}

// Cluster signs user in to VKS cluster name in vSphere Namespace namespace.
func (c *Client) Cluster(ctx context.Context, user string, password []byte, namespace, name string) (Cluster, error) {
	body := map[string]string{"guest_cluster_name": name, "guest_cluster_namespace": namespace}
	var answer loginAnswer
	if err := c.do(ctx, http.MethodPost, "/wcp/login", user, password, body, &answer); err != nil {
		return Cluster{}, err
	}
	t, err := Parse(answer.SessionID)
	if err != nil {
		return Cluster{}, err
	}
	if answer.Server == "" {
		return Cluster{}, fmt.Errorf("the Supervisor gave no address for cluster %s", name)
	}
	ca, err := pemCA(answer.CA)
	if err != nil {
		return Cluster{}, fmt.Errorf("cluster %s: %w", name, err)
	}
	server := answer.Server
	if _, _, err := net.SplitHostPort(server); err != nil {
		server = net.JoinHostPort(server, "6443")
	}
	return Cluster{Token: t, Server: "https://" + server, CA: ca}, nil
}

// Namespaces returns the vSphere Namespaces the user may use, as kubectl vsphere login lists them.
func (c *Client) Namespaces(ctx context.Context, user string, password []byte) ([]string, error) {
	var workloads []struct {
		Namespace string `json:"namespace"`
	}
	if err := c.do(ctx, http.MethodGet, "/wcp/workloads", user, password, nil, &workloads); err != nil {
		return nil, err
	}
	var names []string
	for _, w := range workloads {
		if w.Namespace != "" {
			names = append(names, w.Namespace)
		}
	}
	return names, nil
}

type loginAnswer struct {
	SessionID string `json:"session_id"`
	Server    string `json:"guest_cluster_server"`
	CA        string `json:"guest_cluster_ca"`
}

// do makes one request as user, with password, and reads the JSON answer into out. The copies of the
// password that it makes itself are cleared; net/http's own are not its to clear.
func (c *Client) do(ctx context.Context, method, path, user string, password []byte, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	cred := make([]byte, 0, len(user)+1+len(password))
	cred = append(append(append(cred, user...), ':'), password...)
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString(cred))
	clear(cred)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach the Supervisor: %w", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return &StatusError{Path: path, Code: resp.StatusCode, Answer: firstLine(b)}
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("the Supervisor's %s: %w", path, err)
	}
	return nil
}

// Parse reads a token's subject and expiry. It does not check the signature: the token came
// straight from the Supervisor, over TLS.
func Parse(raw string) (Token, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return Token{}, errors.New("the Supervisor returned no token")
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return Token{}, errors.New("the Supervisor returned a token that is not a JWT")
	}
	var claims struct {
		Sub string `json:"sub"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(b, &claims); err != nil || claims.Sub == "" || claims.Exp == 0 {
		return Token{}, errors.New("the Supervisor returned a token without a subject or expiry")
	}
	return Token{Value: raw, Subject: claims.Sub, Expires: time.Unix(claims.Exp, 0)}, nil
}

// pemCA accepts the cluster CA as PEM, or as base64 of PEM.
func pemCA(s string) ([]byte, error) {
	b := []byte(strings.TrimSpace(s))
	if !bytes.HasPrefix(b, []byte("-----BEGIN")) {
		d, err := base64.StdEncoding.DecodeString(string(b))
		if err != nil {
			return nil, errors.New("the Supervisor gave no usable cluster CA")
		}
		b = d
	}
	if block, _ := pem.Decode(b); block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("the Supervisor gave no usable cluster CA")
	}
	return b, nil
}

func firstLine(b []byte) string {
	s, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
