// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package wcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/testpki"
)

// jwt makes an unsigned token with sub and exp.
func jwt(sub string, exp time.Time) string {
	part := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	return part(map[string]string{"alg": "RS256"}) + "." + part(map[string]any{"sub": sub, "exp": exp.Unix()}) + ".sig"
}

var exp = time.Now().Add(10 * time.Hour).Truncate(time.Second)

// signedIn: the request carries the password, which every pod of the login service takes.
func signedIn(r *http.Request) bool {
	user, pass, _ := r.BasicAuth()
	return user == "Administrator@vsphere.local" && pass == "pa:ss wörd"
}

func supervisor(t *testing.T, ca string) *Client {
	sv := jwt("Administrator@vsphere.local", exp)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch {
		case r.Method == "POST" && r.URL.Path == "/wcp/login" && strings.HasPrefix(auth, "Basic "):
			if !signedIn(r) {
				http.Error(w, "invalid credentials", http.StatusUnauthorized)
				return
			}
			b, _ := io.ReadAll(r.Body)
			if len(b) == 0 {
				json.NewEncoder(w).Encode(map[string]string{"session_id": sv})
				return
			}
			var in map[string]string
			json.Unmarshal(b, &in)
			if in["guest_cluster_name"] != "demo" || in["guest_cluster_namespace"] != "ns1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{
				"session_id": jwt("Administrator@vsphere.local", exp), "guest_cluster_server": "192.0.2.20", "guest_cluster_ca": ca,
			})
		case r.Method == "GET" && r.URL.Path == "/wcp/workloads" && signedIn(r):
			io.WriteString(w, `[{"namespace":"ns1","master_host":"192.0.2.10"},{"namespace":"svc-x"}]`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	return New(strings.TrimPrefix(srv.URL, "https://"), srv.Client())
}

func TestLoginAndCluster(t *testing.T) {
	ca := string(testpki.CA())
	for _, form := range []string{ca, base64.StdEncoding.EncodeToString([]byte(ca))} {
		c := supervisor(t, form)
		ctx := context.Background()
		password := []byte("pa:ss wörd")
		sv, err := c.Login(ctx, "Administrator@vsphere.local", password)
		if err != nil {
			t.Fatal(err)
		}
		if sv.Subject != "Administrator@vsphere.local" || !sv.Expires.Equal(exp) {
			t.Errorf("token %+v", sv)
		}
		cl, err := c.Cluster(ctx, "Administrator@vsphere.local", password, "ns1", "demo")
		if err != nil {
			t.Fatal(err)
		}
		if cl.Server != "https://192.0.2.20:6443" || !strings.HasPrefix(string(cl.CA), "-----BEGIN CERTIFICATE") {
			t.Errorf("cluster %s, CA %.30q", cl.Server, cl.CA)
		}
		ns, err := c.Namespaces(ctx, "Administrator@vsphere.local", password)
		if err != nil || strings.Join(ns, ",") != "ns1,svc-x" {
			t.Errorf("namespaces %v %v", ns, err)
		}
	}
}

func TestLoginRefused(t *testing.T) {
	c := supervisor(t, string(testpki.CA()))
	if _, err := c.Login(context.Background(), "Administrator@vsphere.local", []byte("wrong")); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("got %v", err)
	}
	// After the sign-in, a refusal is the Supervisor's answer, not the password's fault.
	_, err := c.Cluster(context.Background(), "Administrator@vsphere.local", []byte("wrong"), "ns1", "demo")
	if err == nil || errors.Is(err, ErrUnauthorized) || err.Error() != "the Supervisor's /wcp/login answered HTTP 401 invalid credentials" {
		t.Fatalf("got %v", err)
	}
}

func TestParse(t *testing.T) {
	if _, err := Parse("not-a-jwt"); err == nil {
		t.Error("accepted a non-JWT")
	}
	if _, err := Parse(jwt("", exp)); err == nil {
		t.Error("accepted a JWT without a subject")
	}
}
