// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/tokens"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/toolbox"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/wcp"
)

// accessTime bounds access: what it has not got by then is missed.
const accessTime = 45 * time.Second

// access gets all that the user can reach, during the sign-in: the user's vSphere Namespaces, and
// the VKS clusters in them, with a token for each.
//
// Every request to the Supervisor's login service here carries the password, never the Supervisor
// token sv. That service runs on each control plane node, and each of its pods knows only the
// sign-ins that it took itself, for some minutes: a request with sv is refused ("could not login
// with signer", then "invalid credentials") once it reaches another pod or those minutes are over.
// Any pod takes the password, at any time. So this is done once, while the server has the password,
// and not again until the user signs in again. sv is good for the Supervisor's Kubernetes API,
// wherever it goes, until it expires.
//
// Only an answer drops a context: a vSphere Namespace the list leaves out, or one whose clusters
// the user may not list (403) or that has none (404). What cannot be read this time is not taken to
// be gone: what PREV (the access of the user's earlier sign-in, if they are still signed in) has for
// it is kept, with its tokens. missed tells the user what could not be read, and the log has it too.
func (a *App) access(ctx context.Context, user string, password []byte, session string, sv wcp.Token,
	prev toolbox.Access) (acc toolbox.Access, missed tokens.Note) {
	acc = toolbox.Access{Supervisor: toolbox.Endpoint{Server: a.Kube.Base(), CA: a.Kube.CA(), Token: sv.Value}}
	all, err := a.namespaces(ctx, user, password, session)
	if err != nil {
		log.Printf("sign-in for %s: listing the vSphere Namespaces: %v", user, err)
		acc.Namespaces, acc.Clusters = prev.Namespaces, prev.Clusters
		return acc, tokens.Note{
			Text:    "Your vSphere Namespaces and clusters could not be listed.",
			Details: []string{"Your password was accepted, but your vSphere Namespaces could not be listed: " + err.Error()},
		}
	}
	for _, ns := range all {
		if !systemNamespace(ns) {
			acc.Namespaces = append(acc.Namespaces, ns)
		}
	}
	sort.Strings(acc.Namespaces)
	previous := map[string]toolbox.Cluster{}
	for _, c := range prev.Clusters {
		previous[c.Namespace+"/"+c.Name] = c
	}
	var (
		mu       sync.Mutex
		refs     []clusterRef
		unlisted []string // vSphere Namespaces whose clusters could not be listed
		refused  []string // clusters with no token, and none kept
		kept     int      // clusters whose earlier token was kept
		details  []string
	)
	note := func(format string, args ...any) {
		details = append(details, fmt.Sprintf(format, args...))
		log.Printf("sign-in for %s: "+format, append([]any{user}, args...)...)
	}
	asUser := a.Kube.As(sv.Value)
	parallel(acc.Namespaces, 4, func(ns string) {
		found, err := clustersIn(ctx, asUser, ns)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			note("The clusters in %s could not be listed: %v", ns, err)
			unlisted = append(unlisted, ns)
			return
		}
		refs = append(refs, found...)
	})
	for _, ns := range unlisted {
		for _, c := range prev.Clusters {
			if c.Namespace == ns {
				acc.Clusters = append(acc.Clusters, c)
			}
		}
	}
	parallel(refs, 4, func(r clusterRef) {
		c, err := a.WCP.Cluster(ctx, user, password, r.Namespace, r.Name)
		mu.Lock()
		defer mu.Unlock()
		if err == nil {
			acc.Clusters = append(acc.Clusters, toolbox.Cluster{Namespace: r.Namespace, Name: r.Name,
				Endpoint: toolbox.Endpoint{Server: c.Server, CA: c.CA, Token: c.Token.Value}})
			return
		}
		if p, ok := previous[r.String()]; ok {
			note("%s: %v. It keeps the token of your earlier sign-in.", r, err)
			acc.Clusters = append(acc.Clusters, p)
			kept++
			return
		}
		note("%s: %v", r, err)
		refused = append(refused, r.String())
	})
	log.Printf("sign-in for %s: %d vSphere Namespaces, %d of %d clusters", user, len(acc.Namespaces), len(refs)-len(refused)-kept, len(refs))
	if len(details) == 0 {
		return acc, tokens.Note{}
	}
	var text []string
	if n := len(refused); n > 0 {
		text = append(text, count(n, "cluster")+" could not be added.")
	}
	if kept > 0 {
		text = append(text, count(kept, "cluster")+" could not be signed in to again.")
	}
	if n := len(unlisted); n > 0 {
		text = append(text, "The clusters in "+count(n, "vSphere Namespace")+" could not be listed.")
	}
	sort.Strings(details)
	details = append([]string{"Your password was accepted. What went wrong after that:"}, details...)
	if len(refused) > 0 {
		sort.Strings(refused)
		ns, name, _ := strings.Cut(refused[0], "/")
		details = append(details, "To sign in to a cluster without VKS Terminal, on a computer with the VCF CLI: "+
			fmt.Sprintf("vcf context create --endpoint %s --username %s --workload-cluster-name %s --workload-cluster-namespace %s",
				a.SignInAt, user, name, ns))
	}
	return acc, tokens.Note{Text: strings.Join(text, " "), Details: details}
}

// namespaces lists the user's vSphere Namespaces: from vCenter, whose API for it is documented, or,
// if vCenter lists none (it does so only for a user with the Namespaces.ListAccess privilege), from
// the Supervisor's login service.
func (a *App) namespaces(ctx context.Context, user string, password []byte, session string) ([]string, error) {
	names, err := a.Identity.Namespaces(ctx, session, a.Endpoint)
	if err == nil && len(names) > 0 {
		return names, nil
	}
	if err != nil {
		log.Printf("sign-in for %s: vCenter did not list the vSphere Namespaces, so the Supervisor is asked: %v", user, err)
	}
	return a.WCP.Namespaces(ctx, user, password)
}

// clusterRef names a VKS cluster.
type clusterRef struct{ Namespace, Name string }

func (r clusterRef) String() string { return r.Namespace + "/" + r.Name }

// clustersIn lists the VKS clusters in a vSphere Namespace: none if the user may not list them, or
// if there is no such vSphere Namespace.
func clustersIn(ctx context.Context, user *kube.Client, ns string) ([]clusterRef, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"items"`
	}
	err := user.Do(ctx, "GET", "/apis/cluster.x-k8s.io/v1beta1/namespaces/"+url.PathEscape(ns)+"/clusters", nil, &list)
	if kube.IsNotFound(err) || isForbidden(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var refs []clusterRef
	for _, c := range list.Items {
		refs = append(refs, clusterRef{ns, c.Metadata.Name})
	}
	return refs, nil
}

// count is n things: "1 cluster", "2 clusters".
func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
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
