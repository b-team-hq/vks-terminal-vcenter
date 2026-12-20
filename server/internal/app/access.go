// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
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
// be gone: what PREV (the user's earlier sign-in, if they are still signed in) has for it is kept,
// with its tokens. Missed tells the user what could not be read, and the log has it too.
func (a *App) access(ctx context.Context, user string, password []byte, session string, sv wcp.Token,
	prev tokens.SignIn) tokens.SignIn {
	in := tokens.SignIn{Token: sv, Known: map[string]bool{}}
	maps.Copy(in.Known, prev.Known)
	acc := &in.Access
	*acc = toolbox.Access{Supervisor: toolbox.Endpoint{Server: a.Kube.Base(), CA: a.Kube.CA(), Token: sv.Value}}
	all, err := a.namespaces(ctx, user, password, session)
	if err != nil {
		log.Printf("sign-in for %s: listing the vSphere Namespaces: %v", user, err)
		acc.Namespaces, acc.Clusters = prev.Access.Namespaces, prev.Access.Clusters
		in.Missed = tokens.Note{
			Text:    "Your vSphere Namespaces and clusters could not be listed. " + tryAgain,
			Details: []string{"Your password was accepted, but your vSphere Namespaces could not be listed: " + err.Error()},
		}
		return in
	}
	for _, ns := range all {
		if !systemNamespace(ns) {
			acc.Namespaces = append(acc.Namespaces, ns)
		}
	}
	sort.Strings(acc.Namespaces)
	previous := map[string]toolbox.Cluster{}
	for _, c := range prev.Access.Clusters {
		previous[c.Namespace+"/"+c.Name] = c
	}
	var (
		mu      sync.Mutex
		refused []string // clusters with no token, and none kept
		kept    int      // clusters whose earlier token was kept
		unready int      // clusters with no token that are still being made
		details []string
	)
	note := func(format string, args ...any) {
		details = append(details, fmt.Sprintf(format, args...))
		log.Printf("sign-in for %s: "+format, append([]any{user}, args...)...)
	}
	refs, unlisted := a.clusters(ctx, sv.Value, acc.Namespaces)
	for ns, err := range unlisted {
		note("The clusters in %s could not be listed: %v", ns, err)
		for _, c := range prev.Access.Clusters {
			if c.Namespace == ns {
				acc.Clusters = append(acc.Clusters, c)
			}
		}
	}
	parallel(refs, 4, func(r clusterRef) {
		c, err := a.WCP.Cluster(ctx, user, password, r.Namespace, r.Name)
		mu.Lock()
		defer mu.Unlock()
		p, had := previous[r.String()]
		had = had && prev.Known[r.UID] // not one of the same name that is gone
		switch {
		case err == nil:
			acc.Clusters = append(acc.Clusters, toolbox.Cluster{Namespace: r.Namespace, Name: r.Name,
				Endpoint: toolbox.Endpoint{Server: c.Server, CA: c.CA, Token: c.Token.Value}})
		case had:
			note("%s: %v. It keeps the token of your earlier sign-in.", r, err)
			acc.Clusters = append(acc.Clusters, p)
			kept++
		case !r.Ready:
			// Nothing is wrong: watch says so once it can be signed in to.
			log.Printf("sign-in for %s: %s is still being made: %v", user, r, err)
			unready++
			return
		default:
			note("%s: %v", r, err)
			refused = append(refused, r.String())
		}
		in.Known[r.UID] = true
	})
	log.Printf("sign-in for %s: %d vSphere Namespaces, %d of %d clusters", user, len(acc.Namespaces), len(refs)-len(refused)-kept-unready, len(refs))
	if len(details) == 0 {
		return in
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
		details = append(details, "To sign in to a cluster without VKS Terminal, on a computer with the VCF CLI:",
			fmt.Sprintf("vcf context create --endpoint %s --username %s --workload-cluster-name %s --workload-cluster-namespace %s",
				a.SignInAt, user, name, ns))
	}
	in.Missed = tokens.Note{Text: strings.Join(append(text, tryAgain), " "), Details: details}
	return in
}

// tryAgain ends the text of what a sign-in missed. The page makes a link of "Sign in again".
const tryAgain = "Sign in again to try once more."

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

// clusterRef is a VKS cluster, as the Supervisor's Kubernetes API lists it.
type clusterRef struct {
	Namespace, Name string
	// UID tells a cluster from a later one of the same name, which takes other tokens.
	UID string
	// Ready: its control plane has come up, so that users can sign in to it.
	Ready bool
}

func (r clusterRef) String() string { return r.Namespace + "/" + r.Name }

// clusters lists the VKS clusters that the user with Supervisor token TOKEN may list: those in every
// vSphere Namespace, for a user who may list them so (an administrator), or those in NAMESPACES.
// failed has the vSphere Namespaces that could not be read, but not those where the user may not list
// clusters or that are gone.
func (a *App) clusters(ctx context.Context, token string, namespaces []string) (refs []clusterRef, failed map[string]error) {
	user := a.Kube.As(token)
	if all, err := listClusters(ctx, user, "/apis/cluster.x-k8s.io/v1beta1/clusters"); err == nil {
		return all, nil
	}
	var mu sync.Mutex
	failed = map[string]error{}
	parallel(namespaces, 4, func(ns string) {
		found, err := listClusters(ctx, user, "/apis/cluster.x-k8s.io/v1beta1/namespaces/"+url.PathEscape(ns)+"/clusters")
		mu.Lock()
		defer mu.Unlock()
		if err != nil && !kube.IsNotFound(err) && !isForbidden(err) {
			failed[ns] = err
		}
		refs = append(refs, found...)
	})
	return refs, failed
}

// listClusters reads a list of VKS clusters, without those in VCF's own vSphere Namespaces.
func listClusters(ctx context.Context, user *kube.Client, path string) ([]clusterRef, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Namespace string `json:"namespace"`
				Name      string `json:"name"`
				UID       string `json:"uid"`
			} `json:"metadata"`
			Status struct {
				ControlPlaneReady bool `json:"controlPlaneReady"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := user.Do(ctx, "GET", path, nil, &list); err != nil {
		return nil, err
	}
	var refs []clusterRef
	for _, c := range list.Items {
		if m := c.Metadata; !systemNamespace(m.Namespace) {
			refs = append(refs, clusterRef{m.Namespace, m.Name, m.UID, c.Status.ControlPlaneReady})
		}
	}
	return refs, nil
}

// watch tells the page, until ctx ends, of the VKS clusters that the user's sign-in does not know:
// those made since. It looks at once, and then every WatchEvery, at the Supervisor's Kubernetes API
// only, with the user's Supervisor token. Their tokens take the password, so the user has to sign in
// again for them.
func (a *App) watch(ctx context.Context, name string, tell func(message)) {
	tick := time.NewTicker(a.WatchEvery)
	defer tick.Stop()
	said, first := "", true
	for {
		if in, ok := a.Store.Get(name); ok {
			// What could not be read is not taken to be gone.
			if m, sure := a.newClusters(ctx, in); (sure || m.Text != "") && (first || m.Text != said) {
				tell(m)
				said, first = m.Text, false
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// newClusters is the notice of the VKS clusters that sign-in IN does not know and that are ready, with
// no Text if there are none. sure is false if some could not be read.
func (a *App) newClusters(ctx context.Context, in tokens.SignIn) (m message, sure bool) {
	m = message{Type: "notice", ID: "new", Code: "signin"}
	refs, failed := a.clusters(ctx, in.Value, in.Access.Namespaces)
	for _, r := range refs {
		if r.Ready && !in.Known[r.UID] {
			m.Details = append(m.Details, r.String())
		}
	}
	if n := len(m.Details); n > 0 {
		sort.Strings(m.Details)
		them := "them"
		if n == 1 {
			them = "it"
		}
		m.Text = count(n, "new cluster") + ". Sign in again to add " + them + ". Your toolbox and files stay."
	}
	return m, len(failed) == 0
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
