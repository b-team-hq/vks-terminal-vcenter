// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package kube is the little of the Kubernetes API the server uses, against the Supervisor it runs
// in: REST calls as its service account or as a user, and exec over a websocket.
package kube

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/net/websocket"
)

const (
	saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

	// The exec channels of v4.channel.k8s.io: each websocket message starts with one of these.
	Stdin  = 0
	Stdout = 1
	Stderr = 2
	Status = 3
)

// Client calls one Kubernetes API server with one identity.
type Client struct {
	base  string
	ca    []byte
	tls   *tls.Config
	http  *http.Client
	token func() (string, error)
}

// InCluster returns a client for the API server the pod runs under, as its service account.
func InCluster() (*Client, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("not in a pod: KUBERNETES_SERVICE_HOST is not set")
	}
	ca, err := os.ReadFile(saDir + "/ca.crt")
	if err != nil {
		return nil, fmt.Errorf("the service account's CA: %w", err)
	}
	// The token is read for each call: the kubelet renews it.
	token := func() (string, error) {
		b, err := os.ReadFile(saDir + "/token")
		return strings.TrimSpace(string(b)), err
	}
	return New("https://"+net.JoinHostPort(host, port), ca, token)
}

// New returns a client for the API server at base (https://host:port), trusting ca (PEM), with
// the bearer token that token returns.
func New(base string, ca []byte, token func() (string, error)) (*Client, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("no certificate in the API server's CA")
	}
	t := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &Client{
		base:  strings.TrimRight(base, "/"),
		ca:    ca,
		tls:   t,
		http:  &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: t, Proxy: nil}},
		token: token,
	}, nil
}

// As returns a client for the same API server with the user's token.
func (c *Client) As(token string) *Client {
	d := *c
	d.token = func() (string, error) { return token, nil }
	return &d
}

// Base is the API server's address, https://host:port.
func (c *Client) Base() string { return c.base }

// CA is the API server's CA (PEM).
func (c *Client) CA() []byte { return c.ca }

// StatusError is an answer other than 2xx.
type StatusError struct {
	Code    int
	Message string
}

func (e *StatusError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("HTTP %d", e.Code)
}

// IsNotFound reports whether err is a 404.
func IsNotFound(err error) bool { return code(err) == http.StatusNotFound }

// IsConflict reports whether err is a 409.
func IsConflict(err error) bool { return code(err) == http.StatusConflict }

func code(err error) int {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Code
	}
	return 0
}

// Do makes a call. body, if not nil, is sent as JSON; out, if not nil, receives the answer.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	b, err := c.Raw(ctx, method, path, body)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// Raw makes a call and returns the answer's body.
func (c *Client) Raw(ctx context.Context, method, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	token, err := c.token()
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode/100 != 2 {
		var st struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &st)
		return nil, &StatusError{Code: resp.StatusCode, Message: st.Message}
	}
	return b, nil
}

// Exec runs command in a pod's container over a websocket (v4.channel.k8s.io) and returns the
// connection: each message is a channel byte and its data.
func (c *Client) Exec(ctx context.Context, namespace, pod, container string, command []string, tty bool) (*websocket.Conn, error) {
	q := url.Values{}
	q.Set("container", container)
	q.Set("stdin", "true")
	q.Set("stdout", "true")
	q.Set("stderr", fmt.Sprint(!tty))
	q.Set("tty", fmt.Sprint(tty))
	for _, a := range command {
		q.Add("command", a)
	}
	u := strings.Replace(c.base, "https://", "wss://", 1) +
		"/api/v1/namespaces/" + url.PathEscape(namespace) + "/pods/" + url.PathEscape(pod) + "/exec?" + q.Encode()
	cfg, err := websocket.NewConfig(u, c.base)
	if err != nil {
		return nil, err
	}
	token, err := c.token()
	if err != nil {
		return nil, err
	}
	cfg.Protocol = []string{"v4.channel.k8s.io"}
	cfg.Header = http.Header{"Authorization": {"Bearer " + token}}
	cfg.TlsConfig = c.tls
	cfg.Dialer = &net.Dialer{Timeout: 15 * time.Second}
	conn, err := cfg.DialContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("exec in pod %s: %w", pod, err)
	}
	return conn, nil
}

// ExecStatus reads the Status message on channel 3: nil for success.
func ExecStatus(payload []byte) error {
	var st struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(payload, &st); err != nil {
		return fmt.Errorf("unreadable exec status %.100q", payload)
	}
	if st.Status == "Success" {
		return nil
	}
	return errors.New(st.Message)
}
