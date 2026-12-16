// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package kube is a Supervisor's Kubernetes API as VKS Terminal's installers use it: signed in as
// the vSphere administrator, at the Supervisor's API endpoint, which vCenter's trusted roots
// verify.
package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/doc"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/trust"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/vsphere"
)

// The largest answer read from a Supervisor.
const maxAnswer = 64 << 20

// Client is a Supervisor's Kubernetes API, and one user's token for it.
type Client struct {
	// Endpoint is the address of the Supervisor's API, with its port if that is not 443.
	Endpoint string
	// HTTP connects to it, verifying its certificate.
	HTTP *http.Client

	token string
}

// Answer is what the Supervisor answered. Code is 0 if it did not answer.
type Answer struct {
	Code int
	Body []byte
}

// OK is whether the answer is a success: 2xx.
func (a Answer) OK() bool { return a.Code/100 == 2 }

// Unsure is whether another try could get another answer: none, a 429 or a 5xx.
func (a Answer) Unsure() bool {
	return a.Code == 0 || a.Code == http.StatusTooManyRequests || a.Code/100 == 5
}

// Why is why a call did not succeed, in one line: its HTTP code (000 for no answer), and the
// Supervisor's message if it gave one.
func (a Answer) Why() string {
	value, _ := doc.Parse(a.Body)
	message, _ := doc.At(value, "message").(string)
	message = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, message)
	if len(message) > 200 {
		message = message[:200]
	}
	return strings.TrimRight(fmt.Sprintf("HTTP %03d %s", a.Code, message), " ")
}

// Login signs user in to the Supervisor at endpoint.
func Login(ctx context.Context, client *http.Client, endpoint, user, password string) (*Client, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+endpoint+"/wcp/login", nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", vsphere.Basic(user, password))
	var body []byte
	answer, err := client.Do(request)
	if err == nil {
		body, err = trust.Read(answer, maxAnswer)
	}
	if err != nil {
		return nil, fmt.Errorf("could not reach the Supervisor at %s, or vCenter's roots do not verify it", endpoint)
	}
	value, _ := doc.Parse(body)
	token, _ := doc.At(value, "session_id").(string)
	if !vsphere.TokenOK(token) {
		return nil, fmt.Errorf("the Supervisor did not accept the sign-in of %s", user)
	}
	return &Client{Endpoint: endpoint, HTTP: client, token: token}, nil
}

// Call calls the Supervisor's Kubernetes API: path starts at /api or /apis.
func (c *Client) Call(ctx context.Context, method, path string) Answer {
	return c.send(ctx, method, path, nil)
}

// Delete asks the Supervisor to delete the object at path that has that UID, and no other: if
// another object has its name by now, the Supervisor refuses (HTTP 409), and deletes nothing. A
// delete that names no UID would delete whatever has the name, so it is not sent.
func (c *Client) Delete(ctx context.Context, path, uid string) Answer {
	if uid == "" {
		return Answer{}
	}
	options, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]string{"uid": uid}})
	if err != nil {
		return Answer{}
	}
	return c.send(ctx, http.MethodDelete, path, options)
}

func (c *Client) send(ctx context.Context, method, path string, body []byte) Answer {
	var content io.Reader
	if body != nil {
		content = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, "https://"+c.Endpoint+path, content)
	if err != nil {
		return Answer{}
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	answer, err := c.HTTP.Do(request)
	if err != nil {
		return Answer{}
	}
	text, err := trust.Read(answer, maxAnswer)
	if err != nil {
		return Answer{}
	}
	return Answer{answer.StatusCode, text}
}

// Get reads path. ok is whether the Supervisor said what is there: the object, in the answer's
// body, or nothing, for a 404. Any other answer does not say.
func (c *Client) Get(ctx context.Context, path string) (answer Answer, ok bool) {
	answer = c.Call(ctx, http.MethodGet, path)
	if answer.Code == http.StatusNotFound {
		answer.Body = nil
		return answer, true
	}
	return answer, answer.OK()
}
