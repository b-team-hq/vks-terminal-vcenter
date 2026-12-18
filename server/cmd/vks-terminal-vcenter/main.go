// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Command vks-terminal-vcenter serves VKS Terminal for vCenter: a vSphere Client plugin that opens
// a terminal with kubectl and k9s, acting as the signed-in vSphere administrator. With the
// directAddress setting it also serves the users of vSphere Namespaces, who sign in to the
// Supervisor on the page itself. It runs as a Supervisor Service; see the repository's README.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/app"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/certs"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/identity"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/settings"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/signpost"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/tokens"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/toolbox"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/wcp"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/webui"
)

// version is set by the build (-ldflags -X main.version=...).
var version = "dev"

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	s, err := settings.Load(env("SETTINGS", "/etc/vks-terminal-vcenter/settings.json"))
	if err != nil {
		return err
	}
	k, err := kube.InCluster()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	cert, err := certs.Load(ctx, k, s.Namespace)
	cancel()
	if err != nil {
		return err
	}
	a := &app.App{
		Version:     version,
		Privilege:   s.RequiredPrivilege,
		Identity:    identity.New(s.VCenter.Host, client(s.Roots(), s.VCenter.Host, s.VCenter.Address)),
		WCP:         wcp.New(s.Supervisor.Endpoint, client(s.Roots(), "", "")),
		Kube:        k,
		Toolbox:     &toolbox.Manager{Kube: k, Namespace: s.Namespace, Image: s.ToolboxImage},
		Store:       tokens.New(nil),
		Web:         webui.Files(),
		Manifest:    webui.Manifest(),
		Refresh:     10 * time.Minute,
		IdleSignOut: s.IdleSignOut(),

		DirectAddress: s.DirectAddress,
	}
	go a.Run(context.Background())
	direct := "off"
	if s.DirectAddress != "" {
		links := &signpost.Publisher{Kube: k, Address: s.DirectAddress, Image: s.ToolboxImage}
		go links.Run(context.Background())
		direct = links.URL()
	}
	srv := &http.Server{
		Addr:              env("LISTEN", ":8443"),
		Handler:           a.Handler(),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
		// A request's body comes in this long, or never (a terminal clears it once it opens).
		ReadTimeout:    30 * time.Second,
		IdleTimeout:    2 * time.Minute,
		MaxHeaderBytes: 64 << 10,
		ErrorLog:       log.New(os.Stderr, "http: ", log.LstdFlags|log.LUTC),
	}
	log.Printf("vks-terminal-vcenter %s: vCenter %s, Supervisor %s, vSphere Namespace %s, toolbox %s, idle sign-out %s, direct sign-in %s, listening on %s",
		version, s.VCenter.Host, s.Supervisor.Endpoint, s.Namespace, s.ToolboxImage, a.IdleSignOut, direct, srv.Addr)
	return srv.ListenAndServeTLS("", "")
}

// client is an HTTP client that trusts roots only. If address is set, connections to host go to
// address instead (for a vCenter whose name the pod cannot resolve).
func client(roots *x509.CertPool, host, address string) *http.Client {
	d := &net.Dialer{Timeout: 15 * time.Second}
	t := &http.Transport{
		Proxy:               nil,
		TLSClientConfig:     &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 15 * time.Second,
		DialContext:         d.DialContext,
	}
	if address != "" {
		t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if h, port, err := net.SplitHostPort(addr); err == nil && h == host {
				addr = net.JoinHostPort(address, port)
			}
			return d.DialContext(ctx, network, addr)
		}
	}
	return &http.Client{Timeout: 60 * time.Second, Transport: t}
}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
