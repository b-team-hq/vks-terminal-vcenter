// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

// What a review of this installer found, each as the test that failed then (the TestReview tests),
// and the rules that came of it: a remove deletes only what it read, asked about and can show is
// VKS Terminal's, by the object's UID; what cannot be read is not nothing; the file an install
// gives vCenter is this product's; and an install has ended when the Supervisor runs the server
// with the settings it sent. Every reply is written in its test: nothing here listens, and nothing
// is called.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/kube"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/vsphere"
)

// replies answers every call a test's installer makes: the HTTP status and the body.
type replies func(*http.Request) (int, string)

func (f replies) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body := f(r)
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func answering(f replies) *http.Client { return &http.Client{Transport: f} }

// asked is what a test's installer sent, in order: each call as "METHOD path", with its query, and
// its body after a blank if it has one.
type asked []string

// to is a client that notes each call, and answers it with answer's status and body.
func (a *asked) to(answer func(method, path, body string) (int, string)) *http.Client {
	return answering(func(r *http.Request) (int, string) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		path := r.URL.Path
		if r.URL.RawQuery != "" {
			path += "?" + r.URL.RawQuery
		}
		*a = append(*a, strings.TrimSpace(r.Method+" "+path+" "+string(body)))
		return answer(r.Method, path, string(body))
	})
}

// with is the calls that start with prefix.
func (a asked) with(prefix string) []string {
	var calls []string
	for _, call := range a {
		if strings.HasPrefix(call, prefix) {
			calls = append(calls, call)
		}
	}
	return calls
}

func says(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("the error is %v, want one that says %q", err, want)
	}
}

const (
	testNS  = "svc-vks-terminal-vcenter-demo"
	inNS    = "/api/v1/namespaces/" + testNS + "/"
	noItems = `{"kind":"List","items":[]}`
)

// types is a Supervisor's answer about the types of an API group: each can be listed in a namespace.
func types(names ...string) string {
	var entries []string
	for _, name := range names {
		entries = append(entries, fmt.Sprintf(`{"name":%q,"namespaced":true,"verbs":["get","list","delete"]}`, name))
	}
	return `{"resources":[` + strings.Join(entries, ",") + `]}`
}

// items is a Supervisor's list of objects, each given as JSON.
func items(objects ...string) string {
	return `{"kind":"List","items":[` + strings.Join(objects, ",") + `]}`
}

// thing is an object as a Supervisor gives it: its name and UID, and more of its metadata, as
// JSON members, if more is given.
func thing(name, uid string, more ...string) string {
	return fmt.Sprintf(`{"metadata":{"name":%q,"uid":%q%s}}`, name, uid, strings.Join(append([]string{""}, more...), ","))
}

// toolboxPod is a user's toolbox pod, as the server makes it.
func toolboxPod(name, uid string) string {
	return thing(name, uid, `"labels":{"app.kubernetes.io/name":"vks-terminal-vcenter-toolbox","app.kubernetes.io/part-of":"vks-terminal-vcenter"}`,
		`"annotations":{"vks-terminal-vcenter.b-team-hq.github.io/user":"someone@vsphere.local"}`)
}

// only is the delete of the object that has that UID, and no other, as it is sent.
func only(path, uid string) string {
	return "DELETE " + path + ` {"apiVersion":"v1","kind":"DeleteOptions","preconditions":{"uid":"` + uid + `"}}`
}

// --- A remove deletes what is shown to be VKS Terminal's, and that object only ----------------------

// A name like VKS Terminal's, or its label, does not make an object VKS Terminal's to delete: a
// sweep shows it apart, and a remove leaves it.
func TestReviewUnownedPVC(t *testing.T) {
	var sent asked
	gone := false
	in := &installer{wait: func(time.Duration) {}}
	in.kube = &kube.Client{Endpoint: "sup.invalid", HTTP: sent.to(func(method, path, body string) (int, string) {
		switch {
		case method == http.MethodDelete:
			gone = true
			return 200, `{}`
		case path == "/apis":
			return 200, `{"groups":[]}`
		case path == "/api/v1":
			return 200, types("persistentvolumeclaims", "secrets", "configmaps", "pods")
		case path == inNS+"persistentvolumeclaims":
			return 200, items(thing("vks-terminal-vcenter-backup", "backup-uid"))
		case path == inNS+"configmaps":
			return 200, items(thing("notes", "notes-uid", `"labels":{"app.kubernetes.io/part-of":"vks-terminal-vcenter"}`), thing("kube-root-ca.crt", "ca-uid"))
		case path == inNS+"secrets" && !gone:
			return 200, items(thing("vks-terminal-vcenter-tls", "tls-uid"), thing("vks-terminal-vcenter-tls-copy", "copy-uid"))
		case path == inNS+"secrets":
			return 200, items(thing("vks-terminal-vcenter-tls-copy", "copy-uid"))
		case path == inNS+"secrets/vks-terminal-vcenter-tls" && gone:
			return 404, ""
		case strings.HasPrefix(path, inNS+"pods"):
			return 200, noItems
		}
		return 500, ""
	})}
	ctx := context.Background()
	found, err := in.sweep(ctx, testNS)
	if err != nil {
		t.Fatal(err)
	}
	if ours, unsure := names(found.ours), names(found.unsure); !slices.Equal(ours, []string{"secrets/vks-terminal-vcenter-tls"}) ||
		!slices.Equal(unsure, []string{"configmaps/notes", "persistentvolumeclaims/vks-terminal-vcenter-backup", "secrets/vks-terminal-vcenter-tls-copy"}) ||
		!slices.Equal(found.theirs, []string{"configmaps/kube-root-ca.crt"}) {
		t.Errorf("VKS Terminal's are %v, not shown to be its are %v, and others %v", ours, unsure, found.theirs)
	}
	left := in.deleteObjects(ctx, testNS, found.types, found.ours...)
	if deletes := sent.with("DELETE"); len(left) > 0 || !slices.Equal(deletes, []string{only(inNS+"secrets/vks-terminal-vcenter-tls", "tls-uid")}) {
		t.Errorf("a name or a label alone had an object deleted, or the one that is VKS Terminal's was not: %v, left %v", deletes, left)
	}
	// What is said of them: that they are left, and why.
	said := &strings.Builder{}
	showUnsure(shown{said}, testNS, found)
	for _, want := range []string{"Not shown to be VKS Terminal for vCenter's, so not counted, and left by --remove", "persistentvolumeclaims/vks-terminal-vcenter-backup", "configmaps/notes"} {
		if !strings.Contains(said.String(), want) {
			t.Errorf("what is said of them does not say %q: %s", want, said)
		}
	}
}

// Each object is deleted by its UID, once, and then only read: so that what is deleted is what was
// read, and never another object that has its name by then.
func TestDeleteObjects(t *testing.T) {
	var sent asked
	reads := map[string]int{}
	deletes := map[string]int{}
	lists := 0
	in := &installer{wait: func(time.Duration) {}}
	in.kube = &kube.Client{Endpoint: "sup.invalid", HTTP: sent.to(func(method, path, body string) (int, string) {
		name := strings.TrimPrefix(strings.TrimPrefix(path, inNS+"secrets/"), inNS+"pods/")
		switch {
		case path == inNS+"pods"+toolboxQuery:
			// A toolbox that was there, one that a user makes while the remove runs, and a pod that
			// has the label and no user: not a toolbox.
			lists++
			pods := []string{thing("labelled", "l-1", `"labels":{"app.kubernetes.io/name":"vks-terminal-vcenter-toolbox"}`)}
			if deletes["toolbox-first"] == 0 {
				pods = append(pods, toolboxPod("toolbox-first", "t-1"))
			}
			if lists >= 2 && deletes["toolbox-late"] == 0 {
				pods = append(pods, toolboxPod("toolbox-late", "t-2"))
			}
			return 200, items(pods...)
		case method == http.MethodDelete:
			deletes[name]++
			switch {
			case name == "another-by-now":
				return 409, `{"message":"the UID in the precondition does not match"}`
			case name == "gone-already":
				return 404, ""
			case name == "refused":
				return 403, `{"message":"forbidden"}`
			case name == "busy" && deletes[name] == 1:
				return 503, `{"message":"busy"}`
			}
			return 202, `{}`
		case method == http.MethodGet:
			reads[name]++
			switch {
			case name == "slow" && reads[name] < 3:
				return 200, thing(name, "slow-1")
			case name == "replaced":
				return 200, thing(name, "replaced-2")
			}
			return 404, ""
		}
		return 500, ""
	})}
	secret := func(name, uid string) object { return object{kind: "secrets", name: name, uid: uid} }
	left := in.deleteObjects(context.Background(), testNS, nil,
		secret("plain", "plain-1"), secret("slow", "slow-1"), secret("another-by-now", "x-1"), secret("gone-already", "g-1"),
		secret("replaced", "replaced-1"), secret("no-uid", ""), secret("refused", "r-1"), secret("busy", "b-1"), secret("plain", "plain-1"))
	want := []string{
		"secrets/another-by-now: " + another,
		"secrets/replaced: " + another,
		"secrets/no-uid: the Supervisor gave no UID for it, so it cannot be told from another of its name: not deleted",
		"secrets/refused: HTTP 403 forbidden",
	}
	if !slices.Equal(left, want) {
		t.Errorf("left:\n  %s\nwant:\n  %s", strings.Join(left, "\n  "), strings.Join(want, "\n  "))
	}
	for name, n := range map[string]int{"plain": 1, "slow": 1, "another-by-now": 1, "gone-already": 1, "replaced": 1, "no-uid": 0, "refused": 1, "busy": 2, "toolbox-first": 1, "toolbox-late": 1, "labelled": 0} {
		if deletes[name] != n {
			t.Errorf("%s was asked to be deleted %d times, want %d", name, deletes[name], n)
		}
	}
	for name, n := range map[string]int{"plain": 1, "slow": 3, "another-by-now": 0, "gone-already": 0, "replaced": 1, "no-uid": 0, "refused": 0} {
		if reads[name] != n {
			t.Errorf("%s was read %d times after its delete, want %d", name, reads[name], n)
		}
	}
	for _, call := range sent.with("DELETE") {
		if !strings.Contains(call, `"preconditions":{"uid":"`) {
			t.Errorf("a delete names no UID, so it would delete whatever has the name: %s", call)
		}
	}
	if !slices.Contains(sent, only(inNS+"pods/toolbox-late", "t-2")) || !slices.Contains(sent, only(inNS+"secrets/slow", "slow-1")) {
		t.Errorf("the deletes are not of the objects that were read: %v", sent.with("DELETE"))
	}

	// What does not go is waited for 60 tries, and then said; so is a toolbox list that cannot be read.
	sent = nil
	in.kube.HTTP = sent.to(func(method, path, body string) (int, string) {
		switch {
		case strings.HasPrefix(path, inNS+"pods"):
			return 500, `{"message":"no"}`
		case method == http.MethodDelete:
			return 200, `{}`
		}
		return 200, thing("stays", "s-1")
	})
	left = in.deleteObjects(context.Background(), testNS, nil, secret("stays", "s-1"))
	if want := []string{"the toolbox pods, which could not be listed: HTTP 500 no", "secrets/stays: still being deleted"}; !slices.Equal(left, want) ||
		len(sent.with("DELETE")) != 1 || len(sent.with("GET "+inNS+"secrets/stays")) != 59 {
		t.Errorf("left %v after %d deletes and %d reads", left, len(sent.with("DELETE")), len(sent.with("GET "+inNS+"secrets/stays")))
	}
}

// The users' toolbox pods: the list is the Supervisor's answer, or it is not known.
func TestToolboxes(t *testing.T) {
	for name, c := range map[string]struct {
		code         int
		body         string
		pods         int
		why          string
		unsure, said bool
	}{
		"two toolboxes, and a pod with the label only": {200, items(toolboxPod("toolbox-a", "a"), toolboxPod("toolbox-b", "b"),
			thing("labelled", "l", `"labels":{"app.kubernetes.io/name":"vks-terminal-vcenter-toolbox"}`)), 2, "", false, true},
		"none":                         {200, `{"kind":"PodList","items":[]}`, 0, "", false, true},
		"no vSphere Namespace":         {404, `{"message":"not found"}`, 0, "", false, true},
		"not a list":                   {200, `{"kind":"Status","status":"Success"}`, 0, notAList, false, false},
		"a list of something nameless": {200, `{"items":[{"metadata":{}}]}`, 0, notAList, false, false},
		"not JSON":                     {200, `<html>`, 0, notAList, false, false},
		"refused":                      {403, `{"message":"forbidden"}`, 0, "HTTP 403 forbidden", false, false},
		"busy":                         {503, ``, 0, "HTTP 503", true, false},
	} {
		in := &installer{kube: &kube.Client{Endpoint: "sup.invalid", HTTP: answering(func(*http.Request) (int, string) { return c.code, c.body })}}
		pods, why, unsure, said := in.toolboxes(context.Background(), testNS)
		if len(pods) != c.pods || why != c.why || unsure != c.unsure || said != c.said {
			t.Errorf("%s: %d pods, why %q, unsure %t, said %t; want %d, %q, %t, %t", name, len(pods), why, unsure, said, c.pods, c.why, c.unsure, c.said)
		}
	}
}

// --- What cannot be read is not nothing ------------------------------------------------------------

// The service's vSphere Namespace: an answer that is not the list of namespaces, or not vCenter's
// record of the service, does not say that there is none.
func TestReviewNamespaceListShape(t *testing.T) {
	config := base64.StdEncoding.EncodeToString([]byte("namespace: " + testNS + "\n"))
	for name, c := range map[string]struct {
		record     int
		recorded   string
		list       int
		namespaces string
		ns, why    string
	}{
		"vCenter names it, and the Supervisor labels it": {200, `{"yaml_service_config":"` + config + `"}`, 200, items(thing(testNS, "n-1")), testNS, ""},
		"not installed, one labelled":                    {404, ``, 200, items(thing(testNS, "n-1"), thing("someone-elses", "n-2")), testNS, ""},
		"not installed, none labelled":                   {404, ``, 200, `{"kind":"NamespaceList","items":[]}`, "", ""},
		"a list of another shape":                        {404, ``, 200, `{"unexpected":true}`, "", "could not list the service's vSphere Namespaces on the Supervisor: " + notAList},
		"a status for a list":                            {404, ``, 200, `{"kind":"Status","status":"Failure"}`, "", notAList},
		"a list with something nameless":                 {404, ``, 200, `{"items":[{"metadata":{}}]}`, "", notAList},
		"no answer that is a list":                       {404, ``, 200, `<html>`, "", notAList},
		"a list that is refused":                         {404, ``, 403, `{"message":"forbidden"}`, "", "could not list the service's vSphere Namespaces on the Supervisor: HTTP 403 forbidden"},
		"a record that is refused":                       {403, `{"error_type":"UNAUTHORIZED"}`, 200, items(thing(testNS, "n-1")), "", "is there: vCenter answered HTTP 403 UNAUTHORIZED"},
		"a record that vCenter fails to give":            {500, ``, 200, items(thing(testNS, "n-1")), "", "is there: vCenter answered HTTP 500"},
		"a record of another shape":                      {200, `[]`, 200, items(thing(testNS, "n-1")), "", "vCenter's answer about the service is not one this installer knows"},
		"named, and not labelled":                        {200, `{"yaml_service_config":"` + config + `"}`, 200, noItems, "", "the Supervisor does not label it as the service's"},
		"several labelled, none named":                   {404, ``, 200, items(thing(testNS, "n-1"), thing(testNS+"-2", "n-2")), "", "several vSphere Namespaces are labelled as the service's"},
	} {
		in := &installer{sup: vsphere.Supervisor{ID: "s1", Name: "East"}}
		in.vc = &vsphere.Client{Host: "vc.invalid", Wait: func(time.Duration) {}, HTTP: answering(func(*http.Request) (int, string) { return c.record, c.recorded })}
		in.kube = &kube.Client{Endpoint: "sup.invalid", HTTP: answering(func(*http.Request) (int, string) { return c.list, c.namespaces })}
		ns, err := in.serviceNamespace(context.Background())
		if ns != c.ns || (err == nil) != (c.why == "") || (err != nil && !strings.Contains(err.Error(), c.why)) {
			t.Errorf("%s: the namespace %q and the error %v, want %q and %q", name, ns, err, c.ns, c.why)
		}
	}
}

// A sweep: an answer that is not the list that was asked for is not a list of nothing. The types
// it could not list are said, and the ones VKS Terminal makes among them fail a check.
func TestSweepShapes(t *testing.T) {
	sweep := func(answer func(path string) (int, string)) (*inventory, error) {
		in := &installer{kube: &kube.Client{Endpoint: "sup.invalid", HTTP: answering(func(r *http.Request) (int, string) { return answer(r.URL.Path) })}}
		return in.sweep(context.Background(), testNS)
	}
	for name, c := range map[string]struct {
		groups, core string
		why          string
	}{
		"groups that are not a list": {`{"kind":"Status"}`, types("pods"), "the Supervisor's API groups: its answer is not a list of groups"},
		"no groups at all":           {``, types("pods"), "the Supervisor's API groups: "},
		"core types of no shape":     {`{"groups":[]}`, `{"kind":"Status"}`, "the Supervisor's core API: its answer is not a list of types"},
	} {
		found, err := sweep(func(path string) (int, string) {
			switch path {
			case "/apis":
				return 200, c.groups
			case "/api/v1":
				return 200, c.core
			}
			return 200, noItems
		})
		if found != nil || err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: the error %v, want %q", name, err, c.why)
		}
	}

	found, err := sweep(func(path string) (int, string) {
		switch path {
		case "/apis":
			return 200, `{"groups":[{"preferredVersion":{"groupVersion":"apps/v1"}},{"preferredVersion":{"groupVersion":"example.com/v1"}},{"preferredVersion":{"groupVersion":"down.example.com/v1"}}]}`
		case "/api/v1":
			return 200, types("secrets", "configmaps", "pods", "services", "serviceaccounts", "endpoints", "events")
		case "/apis/apps/v1":
			return 200, `{"kind":"Status"}`
		case "/apis/example.com/v1":
			return 200, types("widgets", "gadgets")
		case "/apis/down.example.com/v1":
			return 503, `{"message":"down"}`
		case inNS + "secrets":
			return 200, `{"kind":"Status","status":"Success"}`
		case inNS + "configmaps":
			return 200, `{"items":[{"metadata":{"name":"vks-terminal-vcenter-settings"}},{"metadata":{}}]}`
		case inNS + "pods":
			return 403, `{"message":"forbidden"}`
		case inNS + "services":
			return 404, ``
		case inNS + "serviceaccounts":
			return 200, items(thing("vks-terminal-vcenter", "sa-1"), thing("default", "sa-0"))
		case inNS + "endpoints":
			return 200, `{"kind":"EndpointsList"}`
		case "/apis/example.com/v1/namespaces/" + testNS + "/widgets":
			return 200, `[]`
		case "/apis/example.com/v1/namespaces/" + testNS + "/gadgets":
			return 200, `{"kind":"GadgetList","items":null}`
		}
		return 500, ""
	})
	if err != nil {
		t.Fatal(err)
	}
	var unchecked, product []string
	for _, u := range found.unchecked {
		unchecked = append(unchecked, u.String())
		if u.product() {
			product = append(product, u.kind)
		}
	}
	want := []string{
		"every type in apps: the Supervisor's answer is not a list of types",
		"configmaps: " + notAList,
		"every type in down.example.com: HTTP 503 down",
		"pods: HTTP 403 forbidden",
		"secrets: " + notAList,
		"widgets.example.com: " + notAList,
	}
	if !slices.Equal(unchecked, want) || !slices.Equal(product, []string{"apps", "configmaps", "pods", "secrets"}) {
		t.Errorf("not checked:\n  %s\nwant:\n  %s\nand of those, what VKS Terminal makes: %v", strings.Join(unchecked, "\n  "), strings.Join(want, "\n  "), product)
	}
	if ours := names(found.ours); !slices.Equal(ours, []string{"serviceaccounts/vks-terminal-vcenter"}) || !slices.Equal(found.theirs, []string{"serviceaccounts/default"}) {
		t.Errorf("VKS Terminal's are %v, and others %v", ours, found.theirs)
	}
}

// --- The file an install gives vCenter is this product's -------------------------------------------

// vCenter makes whatever service a file names: the add-on's file is not installed as VKS Terminal
// for vCenter.
func TestReviewWrongPackage(t *testing.T) {
	dir := t.TempDir()
	const pkg = "kind: PackageMetadata\nmetadata:\n  name: vks-terminal.b-team-hq.github.io\n---\n" +
		"kind: Package\nmetadata:\n  name: vks-terminal.b-team-hq.github.io.0.12.0\nspec:\n  refName: vks-terminal.b-team-hq.github.io\n  version: 0.12.0\n"
	if err := os.WriteFile(filepath.Join(dir, packageFile), []byte(pkg), 0600); err != nil {
		t.Fatal(err)
	}
	con, _ := quiet()
	in := &installer{o: &options{files: dir}, con: con}
	err := in.loadPackage(context.Background())
	says(t, err, "supervisor-service.yaml is not a Supervisor Service file of VKS Terminal for vCenter: its Package is of vks-terminal.b-team-hq.github.io, not of vks-terminal-vcenter.b-team-hq.github.io")
	if in.serviceVersion != "" {
		t.Errorf("the add-on's package was taken for this service at version %s", in.serviceVersion)
	}
}

// --- What vCenter has, read before it is changed ----------------------------------------------------

// A service, or a version, that vCenter has deactivated, as a remove that was cut short leaves it,
// is activated: vCenter installs only what is active. And what cannot be read is not added again.
func TestReviewDeactivatedCatalog(t *testing.T) {
	const version = catalogPath + "/versions/0.5.0"
	for name, c := range map[string]struct {
		answers map[string]string // "METHOD path" to "CODE body"; what is not named is a 200 with nothing
		changes []string
		why     string
	}{
		"both deactivated": {map[string]string{"GET " + catalogPath: `200 {"state":"DEACTIVATED"}`, "GET " + version: `200 {"state":"DEACTIVATED"}`},
			[]string{"PATCH /api" + catalogPath + "?action=activate", "PATCH /api" + version + "?action=activate"}, ""},
		"the version deactivated": {map[string]string{"GET " + catalogPath: `200 {"state":"ACTIVATED"}`, "GET " + version: `200 {"state":"DEACTIVATED"}`},
			[]string{"PATCH /api" + version + "?action=activate"}, ""},
		"both active": {map[string]string{"GET " + catalogPath: `200 {"state":"ACTIVATED"}`, "GET " + version: `200 {"state":"ACTIVATED"}`}, nil, ""},
		"an activation that is refused": {map[string]string{"GET " + catalogPath: `200 {"state":"DEACTIVATED"}`, "PATCH " + catalogPath + "?action=activate": `400 {"error_type":"NOT_ALLOWED_IN_CURRENT_STATE"}`},
			[]string{"PATCH /api" + catalogPath + "?action=activate"}, "vCenter refused to activate the service: HTTP 400"},
		"no service":            {map[string]string{"GET " + catalogPath: `404 `}, []string{"POST /api/vcenter/namespace-management/supervisor-services"}, ""},
		"no version":            {map[string]string{"GET " + catalogPath: `200 {"state":"ACTIVATED"}`, "GET " + version: `404 `}, []string{"POST /api" + catalogPath + "/versions"}, ""},
		"a service unread":      {map[string]string{"GET " + catalogPath: `500 `}, nil, "reading the service from vCenter: HTTP 500"},
		"a version unread":      {map[string]string{"GET " + catalogPath: `200 {"state":"ACTIVATED"}`, "GET " + version: `500 `}, nil, "reading version 0.5.0 of the service from vCenter: HTTP 500"},
		"a version refused":     {map[string]string{"GET " + catalogPath: `200 {"state":"ACTIVATED"}`, "GET " + version: `403 `}, nil, "reading version 0.5.0 of the service from vCenter: HTTP 403"},
		"a service of no shape": {map[string]string{"GET " + catalogPath: `200 []`}, nil, "vCenter's answer about the service is not one this installer knows"},
	} {
		var sent asked
		con, _ := quiet()
		in := &installer{con: con, serviceVersion: "0.5.0", pkg: []byte("the file")}
		in.vc = &vsphere.Client{Host: "vc.invalid", HTTP: sent.to(func(method, path, body string) (int, string) {
			answer, named := c.answers[method+" "+strings.TrimPrefix(path, "/api")]
			if !named {
				return 200, ""
			}
			code, text, _ := strings.Cut(answer, " ")
			n := 0
			fmt.Sscan(code, &n)
			return n, text
		})}
		err := in.addService(context.Background())
		var changes []string
		for _, call := range sent {
			if !strings.HasPrefix(call, "GET ") {
				call, _, _ = strings.Cut(call, " {") // without what was sent
				changes = append(changes, call)
			}
		}
		if !slices.Equal(changes, c.changes) || (err == nil) != (c.why == "") || (err != nil && !strings.Contains(err.Error(), c.why)) {
			t.Errorf("%s: it changed %v and the error is %v; want %v and %q", name, changes, err, c.changes, c.why)
		}
	}
}

// The Supervisor installs the file that vCenter has for a version: this run's only if this run
// added the version. That file is the one whose defaults an install is held against.
func TestCatalogFile(t *testing.T) {
	mine, theirs := "refName: mine\nidleSignOutMinutes: 60\n", "refName: theirs\nidleSignOutMinutes: 15\n"
	encoded := base64.StdEncoding.EncodeToString([]byte(theirs))
	for name, c := range map[string]struct {
		service, version string // vCenter's answers about the service and about the version: "404" if it has none
		want             string
	}{
		"no service: this run adds it":   {"404", "404", mine},
		"no version: this run adds it":   {`{"state":"ACTIVATED"}`, "404", mine},
		"a version that was there":       {`{"state":"ACTIVATED"}`, `{"state":"ACTIVATED","content":"` + encoded + `"}`, theirs},
		"its content in lines":           {`{"state":"ACTIVATED"}`, `{"state":"ACTIVATED","content":"` + encoded[:20] + `\n` + encoded[20:] + `\n"}`, theirs},
		"a version with no content":      {`{"state":"ACTIVATED"}`, `{"state":"ACTIVATED"}`, ""},
		"content that is not base64":     {`{"state":"ACTIVATED"}`, `{"state":"ACTIVATED","content":"refName: theirs"}`, ""},
		"content that is something else": {`{"state":"ACTIVATED"}`, `{"state":"ACTIVATED","content":{"a":1}}`, ""},
	} {
		var sent asked
		con, _ := quiet()
		in := &installer{con: con, pkg: []byte(mine), serviceVersion: "0.5.0", catalog: []byte("from another run")}
		in.vc = &vsphere.Client{Host: "vc.invalid", Wait: func(time.Duration) {}, HTTP: sent.to(func(method, path, body string) (int, string) {
			answer := c.service
			switch {
			case method != http.MethodGet:
				return 204, ``
			case strings.HasSuffix(path, "/versions/0.5.0"):
				answer = c.version
			}
			if answer == "404" {
				return 404, `{}`
			}
			return 200, answer
		})}
		if err := in.addService(context.Background()); err != nil || string(in.catalog) != c.want {
			t.Errorf("%s: the file is %q and the error %v; want %q\n  %s", name, in.catalog, err, c.want, strings.Join(sent, "\n  "))
		}
	}
}

// The service goes from vCenter only if every version it has can be read: one that is not shown
// would be left, and the service with it.
func TestDeleteFromCatalog(t *testing.T) {
	for name, c := range map[string]struct {
		versions string
		refuse   string // the call that vCenter answers with a 400
		gone     string // what answers 404 to its delete
		after    int    // vCenter's answer about the service, afterwards
		changes  int
		stays    bool
		why      string
	}{
		"two versions":                 {`[{"version":"0.4.0"},{"version":"0.5.0"}]`, "", "", 404, 6, false, ""},
		"none":                         {`[]`, "", "", 404, 2, false, ""},
		"gone by itself":               {`[{"version":"0.5.0"}]`, "", "DELETE", 404, 4, false, ""},
		"deactivated already":          {`[{"version":"0.5.0"}]`, "PATCH", "", 404, 4, false, ""},
		"still there afterwards":       {`[{"version":"0.5.0"}]`, "", "", 200, 4, true, ""},
		"a version it will not delete": {`[{"version":"0.5.0"}]`, "DELETE", "", 200, 2, false, "vCenter refused to delete version 0.5.0: HTTP 400"},
		"versions of another shape":    {`{"versions":[]}`, "", "", 200, 0, false, "could not read the service's versions in vCenter: HTTP 200"},
		"versions unread":              {``, "", "", 200, 0, false, "the service is not deleted"},
		"a version that is none":       {`[{"version":"0.5.0"},{"name":"x"}]`, "", "", 200, 0, false, "vCenter's list of the service's versions has one that is no version (nothing): the service is not deleted"},
		"a version that is a path":     {`[{"version":"../../x"}]`, "", "", 200, 0, false, "has one that is no version"},
	} {
		var sent asked
		con, _ := quiet()
		in := &installer{con: con}
		in.vc = &vsphere.Client{Host: "vc.invalid", Wait: func(time.Duration) {}, HTTP: sent.to(func(method, path, body string) (int, string) {
			switch {
			case method == http.MethodGet && strings.HasSuffix(path, "/versions"):
				return 200, c.versions
			case method == http.MethodGet:
				return c.after, `{}`
			case method == c.refuse:
				return 400, `{}`
			case method == c.gone:
				return 404, ``
			}
			return 204, ``
		})}
		stays, err := in.deleteFromCatalog(context.Background())
		if changes := len(sent) - len(sent.with("GET ")); changes != c.changes || stays != c.stays || (err == nil) != (c.why == "") || (err != nil && !strings.Contains(err.Error(), c.why)) {
			t.Errorf("%s: %d changes, stays %t, the error %v; want %d, %t, %q\n  %s", name, changes, stays, err, c.changes, c.stays, c.why, strings.Join(sent, "\n  "))
		}
	}
}

// --- Which Supervisor, and what a remove asks --------------------------------------------------------

func TestPick(t *testing.T) {
	all := []vsphere.Supervisor{{ID: "s1", Name: "East"}, {ID: "s2", Name: "West"}, {ID: "s3", Name: "West"}, {ID: "East", Name: "s9"}}
	for _, c := range []struct{ wanted, id, why string }{
		{"s2", "s2", ""},
		{"s9", "East", ""},
		{"East", "East", ""}, // an ID comes before a name
		{"West", "", "vCenter has 2 Supervisors named West: pass --supervisor with the ID of one (s2, s3)"},
		{"North", "", "vCenter has no Supervisor North (it has: East, West, West, s9)"},
		{"east", "", "vCenter has no Supervisor east"},
	} {
		got, err := pick(all, c.wanted)
		if c.why != "" {
			says(t, err, c.why)
		} else if err != nil || got.ID != c.id {
			t.Errorf("%s is Supervisor %s, with the error %v; want %s", c.wanted, got.ID, err, c.id)
		}
	}
	_, err := pick(nil, "East")
	says(t, err, "vCenter has no Supervisor East (it has: none)")
}

// The question a remove asks says where, what, and what it costs, before anything is deleted:
// whatever is there now.
func TestRemovalQuestion(t *testing.T) {
	in := &installer{o: &options{vcenter: "vc.example.com"}, sup: vsphere.Supervisor{ID: "s1", Name: "East"}}
	const (
		start  = "Remove VKS Terminal for vCenter from Supervisor East on vc.example.com: "
		cost   = "This stops every user's running toolbox work and permanently deletes the files in their toolboxes ("
		backup = "): back up anything needed first."
		whole  = " The Supervisor may also delete the service's whole vSphere Namespace, " + testNS + ", with anything else that is in it."
	)
	for name, c := range map[string]struct {
		ns                                 string
		installed, registered, fromVCenter bool
		others                             []string
		pods                               int
		want                               string
	}{
		"everything": {testNS, true, true, true, nil, 3, start + "delete every user's toolbox pod, uninstall the service, delete what is left of it in its vSphere Namespace, " +
			"unregister its plugin, then delete the service from vCenter? " + cost + "3 toolbox pods now" + backup + whole},
		"one toolbox, and the service kept": {testNS, true, true, false, nil, 1, start + "delete every user's toolbox pod, uninstall the service, delete what is left of it in its vSphere Namespace, " +
			"then unregister its plugin? " + cost + "1 toolbox pod now" + backup + whole},
		"no toolbox now": {testNS, true, false, false, nil, 0, start + "delete every user's toolbox pod, uninstall the service, then delete what is left of it in its vSphere Namespace? " +
			cost + "none now, and one made before this ends goes too" + backup + whole},
		"what an uninstall left": {testNS, false, false, true, nil, 2, start + "delete every user's toolbox pod, delete what is left of it in its vSphere Namespace, then delete the service from vCenter? " +
			cost + "2 toolbox pods now" + backup + whole},
		"another Supervisor has it too": {testNS, true, false, false, []string{"West", "North"}, 0, start + "delete every user's toolbox pod, uninstall the service, " +
			"then delete what is left of it in its vSphere Namespace? " + cost + "none now, and one made before this ends goes too" + backup + whole +
			" The plugin and the service in vCenter stay: Supervisor West, North has the service too."},
		"only the plugin":             {"", false, true, false, nil, 0, start + "unregister its plugin?"},
		"only the service in vCenter": {"", false, false, true, nil, 0, start + "delete the service from vCenter?"},
		"the plugin and the service":  {"", false, true, true, nil, 0, start + "unregister its plugin, then delete the service from vCenter?"},
	} {
		if got := in.removal(c.ns, c.installed, c.registered, c.fromVCenter, c.others, c.pods); got != c.want {
			t.Errorf("%s:\n  %s\nwant:\n  %s", name, got, c.want)
		}
	}
}

// --- An install has ended when the Supervisor runs the server with the settings it sent --------------

// running is a Supervisor that has the server's settings and its Deployment: the settings as
// settings.json has them, the settings the Deployment makes its pods for, and its status.
type running struct {
	settings, made                                     string
	generation, observed, replicas, updated, available int
	code                                               int // the Supervisor's answer, if it is not 200
}

// kube is the Supervisor's Kubernetes API with that.
func (r *running) kube() *kube.Client {
	return &kube.Client{Endpoint: "sup.invalid", HTTP: answering(func(request *http.Request) (int, string) {
		sum := sha256.Sum256([]byte(r.made))
		switch path := request.URL.Path; {
		case r.code != 0:
			return r.code, `{"message":"no"}`
		case path == inNS+"configmaps/vks-terminal-vcenter-settings":
			data, _ := json.Marshal(map[string]string{"settings.json": r.settings})
			return 200, `{"metadata":{"name":"vks-terminal-vcenter-settings"},"data":` + string(data) + `}`
		case path == "/apis/apps/v1/namespaces/"+testNS+"/deployments/vks-terminal-vcenter":
			return 200, fmt.Sprintf(`{"metadata":{"name":"vks-terminal-vcenter","generation":%d},"spec":{"replicas":1,"template":{"metadata":{"annotations":{%q:%q}}}},`+
				`"status":{"observedGeneration":%d,"replicas":%d,"updatedReplicas":%d,"availableReplicas":%d}}`,
				r.generation, settingsAnnotation, hex.EncodeToString(sum[:]), r.observed, r.replicas, r.updated, r.available)
		}
		return 404, `{"message":"not found"}`
	})}
}

// rendered is the settings as the service's package writes them for the server: what vCenter was
// sent, with the namespace and the defaults that the package adds.
func rendered(t *testing.T, in *installer, idle int) string {
	t.Helper()
	sent, err := in.serviceValues()
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := json.Unmarshal(sent, &values); err != nil {
		t.Fatal(err)
	}
	values["namespace"], values["idleSignOutMinutes"], values["requiredPrivilege"] = testNS, idle, "VirtualMachine.Interact.ConsoleInteract"
	text, _ := json.Marshal(values)
	return string(text)
}

func TestApplied(t *testing.T) {
	con, _ := quiet()
	in := &installer{o: &options{vcenter: "vc.example.com", idle: "61"}, con: con, ns: testNS, trusted: "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n",
		sup: vsphere.Supervisor{ID: "s1", Name: "East", Endpoint: "192.0.2.1"}, wait: func(time.Duration) {}}
	now, before := rendered(t, in, 61), rendered(t, in, 60)
	for name, c := range map[string]struct {
		running
		unmet   string
		lasting bool
	}{
		"this install's settings, running": {running{now, now, 4, 4, 1, 1, 1, 0}, "", false},
		"the settings from before":         {running{before, before, 3, 3, 1, 1, 1, 0}, "the server's settings are not this install's yet: idleSignOutMinutes is 60, not 61", false},
		"new settings, pods for the old":   {running{now, before, 3, 3, 1, 1, 1, 0}, "the server's Deployment does not make its pods for these settings yet", false},
		"a Deployment not taken up yet":    {running{now, now, 4, 3, 1, 1, 1, 0}, "the Supervisor has not taken up the server's Deployment as it is now", false},
		"the new pod not made yet":         {running{now, now, 4, 4, 0, 0, 0, 0}, "the server's pod for these settings is not running yet (0 of 1 available)", false},
		"the new pod not ready yet":        {running{now, now, 4, 4, 1, 1, 0, 0}, "the server's pod for these settings is not running yet (0 of 1 available)", false},
		"the pod from before still there":  {running{now, now, 4, 4, 2, 1, 1, 0}, "the server's pod from before is still there", false},
		"settings that are not JSON":       {running{"not JSON", now, 4, 4, 1, 1, 1, 0}, "have no settings.json that can be read", false},
		"a Supervisor that refuses":        {running{now, now, 4, 4, 1, 1, 1, 403}, "the server's settings (configmaps/vks-terminal-vcenter-settings) could not be read: HTTP 403 no", true},
		"a Supervisor that is busy":        {running{now, now, 4, 4, 1, 1, 1, 503}, "could not be read: HTTP 503 no", false},
		"no settings there":                {running{now, now, 4, 4, 1, 1, 1, 404}, "the server's settings (configmaps/vks-terminal-vcenter-settings) is not there", false},
	} {
		in.kube = c.kube()
		if unmet, lasting := in.applied(context.Background()); lasting != c.lasting || (unmet == "") != (c.unmet == "") || !strings.Contains(unmet, c.unmet) {
			t.Errorf("%s: %q (lasting: %t), want %q (%t)", name, unmet, lasting, c.unmet, c.lasting)
		}
	}
	// directAddress is off unless an install sends it: one the server still has is not this install's.
	direct := strings.Replace(now, `{`, `{"directAddress":"terminal.example.com",`, 1)
	in.kube = (&running{direct, direct, 4, 4, 1, 1, 1, 0}).kube()
	if unmet, lasting := in.applied(context.Background()); lasting || !strings.Contains(unmet, "directAddress is still set, which this install leaves off") {
		t.Errorf("a direct address from before: %q (lasting: %t)", unmet, lasting)
	}
	in.o.directAddress = "terminal.example.com"
	if unmet, _ := in.applied(context.Background()); unmet != "" {
		t.Errorf("this install's direct address: %s", unmet)
	}
	in.kube = (&running{now, now, 4, 4, 1, 1, 1, 0}).kube()
	if unmet, _ := in.applied(context.Background()); !strings.Contains(unmet, "directAddress is (none), not terminal.example.com") && !strings.Contains(unmet, "directAddress is") {
		t.Errorf("a direct address not taken up yet: %q", unmet)
	}
	in.o.directAddress = ""
	// A setting that is not given is the package's default, whatever it is: nothing to hold against.
	in.o.idle = ""
	in.kube = (&running{before, before, 3, 3, 1, 1, 1, 0}).kube()
	if unmet, _ := in.applied(context.Background()); unmet != "" {
		t.Errorf("an install that gives no idle sign-out, on a server with the default: %s", unmet)
	}
}

// An install that does not send a setting leaves it at the package's default. Until the Supervisor
// has taken the install up, the server still runs with the setting from before, its settings and
// its pods all in step with one another: as after --reset-settings, which sends nothing of what was
// set. That is not this install's settings yet.
func TestAppliedDefaults(t *testing.T) {
	con, _ := quiet()
	image, other := "registry.example.com/vks-terminal@sha256:"+strings.Repeat("0", 64), "registry.example.com/vks-terminal@sha256:"+strings.Repeat("1", 64)
	in := &installer{o: &options{vcenter: "vc.example.com"}, con: con, ns: testNS, trusted: "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n",
		sup: vsphere.Supervisor{ID: "s1", Name: "East", Endpoint: "192.0.2.1"}, wait: func(time.Duration) {}}
	file := []byte("              config/values.yaml: |\n                requiredPrivilege: Namespaces.Manage\n                idleSignOutMinutes: 60\n                toolboxImage: " + image + "\n")
	// server is a server that runs with these settings, as the package writes them: its pods are
	// made for them, and there.
	server := func(idle int, privilege, toolbox string) *kube.Client {
		t.Helper()
		sent, err := in.serviceValues()
		if err != nil {
			t.Fatal(err)
		}
		var values map[string]any
		if err := json.Unmarshal(sent, &values); err != nil {
			t.Fatal(err)
		}
		values["namespace"], values["idleSignOutMinutes"], values["requiredPrivilege"], values["toolboxImage"] = testNS, idle, privilege, toolbox
		text, _ := json.Marshal(values)
		return (&running{string(text), string(text), 3, 3, 1, 1, 1, 0}).kube()
	}
	// The defaults are those of the file vCenter has for the version, not of this run's: the
	// Supervisor installs vCenter's.
	in.pkg = []byte("idleSignOutMinutes: 15\nrequiredPrivilege: Other.Privilege\ntoolboxImage: " + other + "\n")
	for name, c := range map[string]struct {
		idle  string // --idle-sign-out, if this install gives it
		file  []byte // the Supervisor Service file that vCenter has for the version
		kube  *kube.Client
		unmet string
	}{
		"the defaults, running":             {"", file, server(60, "Namespaces.Manage", image), ""},
		"the idle sign-out from before":     {"", file, server(61, "Namespaces.Manage", image), "the server's settings are not this install's yet: idleSignOutMinutes is 61, not this version's default, 60"},
		"the privilege from before":         {"", file, server(60, "System.View", image), "the server's settings are not this install's yet: requiredPrivilege is System.View, not this version's default, Namespaces.Manage"},
		"the toolbox image from before":     {"", file, server(60, "Namespaces.Manage", other), "the server's settings are not this install's yet: toolboxImage is not this version's default, which this install leaves it at"},
		"a setting given: it, running":      {"61", file, server(61, "Namespaces.Manage", image), ""},
		"a setting given: the default runs": {"61", file, server(60, "Namespaces.Manage", image), "the server's settings are not this install's yet: idleSignOutMinutes is 60, not 61"},
		"a file whose defaults are unread":  {"", []byte("requiredPrivilege:\n  default: Namespaces.Manage\n"), server(61, "System.View", other), ""},
		"a version whose file is unread":    {"", nil, server(61, "System.View", other), ""},
	} {
		in.o.idle, in.catalog, in.kube = c.idle, c.file, c.kube
		if unmet, lasting := in.applied(context.Background()); unmet != c.unmet || lasting {
			t.Errorf("%s: %q (lasting: %t), want %q", name, unmet, lasting, c.unmet)
		}
	}
}

func TestCovers(t *testing.T) {
	parse := func(text string) any {
		var value any
		d := json.NewDecoder(strings.NewReader(text))
		d.UseNumber()
		if err := d.Decode(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	long := strings.Repeat("a", 81)
	for _, c := range []struct{ sent, has, differs string }{
		{`{"a":"1","b":{"c":"2"}}`, `{"a":"1","b":{"c":"2","d":"more"},"e":"more"}`, ""},
		{`{"a":1}`, `{"a":1}`, ""},
		{`{"a":""}`, `{}`, ""},
		{`{"a":"","b":{"c":""}}`, `{"b":null}`, ""},
		{`{"a":61}`, `{"a":60}`, "a is 60, not 61"},
		{`{"a":61}`, `{"a":"61"}`, ""}, // as a number is written
		{`{"b":{"c":"x"}}`, `{"b":{"c":"y"}}`, "b.c is y, not x"},
		{`{"b":{"c":"x"}}`, `{"b":{}}`, "b.c is nothing, not x"},
		{`{"b":{"c":"x"}}`, `{}`, "b.c is nothing, not x"},
		{`{"b":{"c":"x"}}`, `{"b":"x"}`, "b.c is nothing, not x"},
		{`{"a":"x"}`, `{"a":{"b":"x"}}`, "a is not what this install sent"},
		{`{"a":"x"}`, `{"a":["x"]}`, "a is not what this install sent"},
		{`{"a":"x"}`, `{"a":true}`, "a is not what this install sent"},
		{`{"a":"line\nline"}`, `{"a":"line"}`, "a is not what this install sent"},
		{`{"a":"` + long + `"}`, `{"a":"short"}`, "a is not what this install sent"},
		{`{"z":"1","a":"2"}`, `{}`, "a is nothing, not 2"}, // in order, so that two runs say the same
	} {
		if differs := covers(parse(c.sent), parse(c.has), ""); differs != c.differs {
			t.Errorf("sent %s, has %s: %q, want %q", c.sent, c.has, differs, c.differs)
		}
	}
}

// An install over the version that is installed, with one setting changed: vCenter reports
// CONFIGURED from before it begins, and everything an install makes is there from before. Neither
// says that the setting is in place: the wait is for the Supervisor to run the server with it.
func TestReviewStaleSameVersion(t *testing.T) {
	const v = "0.5.0"
	con, said := quiet()
	waited := time.Duration(0)
	in := &installer{o: &options{vcenter: "vc.example.com", idle: "61"}, con: con, serviceVersion: v, ns: testNS, address: "plugin.invalid",
		sup: vsphere.Supervisor{ID: "s1", Name: "East", Endpoint: "192.0.2.1"}}
	in.wait = func(d time.Duration) { waited += d }
	now, before := rendered(t, in, 61), rendered(t, in, 60)
	server := &running{before, before, 3, 3, 1, 1, 1, 0}
	objects := func(kind string) string {
		var listed []string
		for _, made := range append(slices.Clone(installMakes), "replicasets.apps/vks-terminal-vcenter-5d8f7", serverPods+"5d8f7-abcde") {
			if of, name, _ := strings.Cut(made, "/"); strings.Split(of, ".")[0] == kind {
				var owner []string
				switch kind {
				case "replicasets":
					owner = []string{`"ownerReferences":[{"kind":"Deployment","name":"vks-terminal-vcenter","uid":"uid-of-vks-terminal-vcenter"}]`}
				case "pods":
					owner = []string{`"ownerReferences":[{"kind":"ReplicaSet","name":"vks-terminal-vcenter-5d8f7","uid":"uid-of-vks-terminal-vcenter-5d8f7"}]`}
				}
				listed = append(listed, thing(name, "uid-of-"+name, owner...))
			}
		}
		return items(listed...)
	}
	in.vc = &vsphere.Client{Host: "vc.invalid", Wait: in.wait, HTTP: answering(func(r *http.Request) (int, string) {
		switch path := r.URL.Path; {
		case path == "/api"+in.servicePath():
			return 200, `{"config_status":"CONFIGURED","current_version":"` + v + `"}`
		case path == "/api"+catalogPath:
			return 200, `{}`
		case path == "/api"+catalogPath+"/versions":
			return 200, `[{"version":"` + v + `"}]`
		case strings.HasSuffix(path, "/FindExtension"):
			return 200, `{"version":"` + v + `","client":[{"url":"` + in.manifestAddress() + `"}]}`
		}
		return 404, ``
	})}
	supervisor := func(r *http.Request) (int, string) {
		switch path := r.URL.Path; {
		case path == "/apis":
			return 200, `{"groups":[{"preferredVersion":{"groupVersion":"apps/v1"}},{"preferredVersion":{"groupVersion":"rbac.authorization.k8s.io/v1"}}]}`
		case path == "/api/v1":
			return 200, types("pods", "services", "serviceaccounts", "configmaps", "secrets")
		case path == "/apis/apps/v1":
			return 200, types("deployments", "replicasets")
		case path == "/apis/rbac.authorization.k8s.io/v1":
			return 200, types("roles", "rolebindings")
		case path == "/api/v1/namespaces":
			return 200, items(thing(testNS, "uid-of-the-namespace"))
		case r.URL.RawQuery != "":
			return 200, noItems // no toolbox pods
		case strings.Contains(path, "/namespaces/"+testNS+"/") && strings.Count(path, "/") == strings.Count(inNS, "/") || strings.HasSuffix(path, "/deployments") ||
			strings.HasSuffix(path, "/replicasets") || strings.HasSuffix(path, "/roles") || strings.HasSuffix(path, "/rolebindings"):
			return 200, objects(path[strings.LastIndex(path, "/")+1:])
		}
		return server.kube().HTTP.Transport.(replies)(r)
	}
	in.kube = &kube.Client{Endpoint: "sup.invalid", HTTP: answering(supervisor)}
	ctx := context.Background()

	// vCenter's report is taken for what it is: the service is configured, at this version.
	if err := in.waitConfigured(ctx); err != nil {
		t.Fatal(err)
	}
	// The Supervisor never runs the server with the 61 minutes that were sent: the install fails.
	err := in.waitApplied(ctx)
	says(t, err, "the Supervisor does not run the server with this install's settings after 15 minutes: the server's settings are not this install's yet: idleSignOutMinutes is 60, not 61")
	if waited != 179*5*time.Second {
		t.Errorf("it waited %v for the settings, want 15 minutes less its last pause", waited)
	}
	// And the check an install ends with does not pass on what is there from before.
	err = in.checkInstall(ctx, nil)
	says(t, err, "installed, but what is there differs from what an install makes")
	if !strings.Contains(said.String(), "idleSignOutMinutes is 60, not 61") {
		t.Errorf("the check does not say what differs: %s", said)
	}

	// The Supervisor takes the settings up while the install waits: first the settings, then the
	// Deployment, then the new pod, then the old one goes.
	said.Reset()
	step := 0
	in.wait = func(time.Duration) {
		switch step++; step {
		case 2:
			server.settings = now
		case 4:
			server.made, server.generation, server.updated, server.available = now, 4, 0, 0
		case 5:
			server.observed, server.replicas = 4, 0
		case 6:
			server.replicas, server.updated = 1, 1
		case 8:
			server.available = 1
		}
	}
	if err := in.waitApplied(ctx); err != nil || step != 8 {
		t.Errorf("a Supervisor that takes the settings up: %v after %d waits, want none after 8", err, step)
	}
	if !strings.Contains(said.String(), "Waiting for the Supervisor to run the server with this install's settings") || !strings.Contains(said.String(), "it does") {
		t.Errorf("the wait does not say what it waits for: %s", said)
	}
	if err := in.checkInstall(ctx, nil); err != nil {
		t.Errorf("the check after that: %v\n%s", err, said)
	}
	// An install that changes nothing does not wait at all.
	step = 0
	if err := in.waitApplied(ctx); err != nil || step != 0 {
		t.Errorf("nothing to take up: %v after %d waits", err, step)
	}
	// What the Supervisor refuses to show is not waited for.
	server.code = 403
	step = 0
	err = in.waitApplied(ctx)
	says(t, err, "whether the Supervisor runs the server with this install's settings could not be checked")
	if step != 0 {
		t.Errorf("it waited %d times for what the Supervisor refuses", step)
	}
}

// --- The address an upgrade keeps -------------------------------------------------------------------

// A setting that an upgrade keeps is read, or the upgrade stops: the address is not lost without
// a word because its name is written in quotes.
func TestReviewQuotedAddress(t *testing.T) {
	keep := func(settings string) (*installer, error) {
		con, _ := quiet()
		in := &installer{o: &options{}, con: con}
		record, _ := json.Marshal(map[string]string{"yaml_service_config": base64.StdEncoding.EncodeToString([]byte(settings))})
		return in, in.keepSettings(vsphere.Answer{Code: 200, Body: record})
	}
	for _, settings := range []string{
		"vcenter:\n  host: vc.example.test\n  \"address\": 192.0.2.10\nidleSignOutMinutes: 30\n",
		"vcenter:\n  'host': vc.example.test\n  'address': \"192.0.2.10\"\n",
		"vcenter:\n  host: vc.example.test\n  address: 192.0.2.10\n",
	} {
		if in, err := keep(settings); err != nil || in.o.vcAddress != "192.0.2.10" {
			t.Errorf("%q: the address kept is %q, with the error %v", settings, in.o.vcAddress, err)
		}
	}
	// A line that could be the address written another way is not passed over.
	for _, settings := range []string{
		"vcenter:\n  host: vc.example.test\n  ? address\n  : 192.0.2.10\n",
		"vcenter:\n  host: vc.example.test\n  \"address\" : 192.0.2.10\n",
		"vcenter:\n  host: vc.example.test\n  \"addr\\u0065ss\": 192.0.2.10\n",
		"vcenter:\n  host: vc.example.test\n  !!str address: 192.0.2.10\n",
		"\"vcenter\":\n  address: 192.0.2.10\n",
	} {
		in, err := keep(settings)
		says(t, err, "cannot read vcenter.address in the settings vCenter keeps for the installed service")
		if in.o.vcAddress != "" {
			t.Errorf("%q: an address %q was kept from settings that cannot be read", settings, in.o.vcAddress)
		}
	}
}

// An upgrade keeps the direct address, so that it does not close the terminal to the users of
// vSphere Namespaces without a word; --reset-settings turns it off, and an option replaces it.
func TestKeepDirectAddress(t *testing.T) {
	keep := func(o *options, settings string) (*installer, error) {
		con, _ := quiet()
		in := &installer{o: o, con: con}
		record, _ := json.Marshal(map[string]string{"yaml_service_config": base64.StdEncoding.EncodeToString([]byte(settings))})
		return in, in.keepSettings(vsphere.Answer{Code: 200, Body: record})
	}
	const privilege = `"requiredPrivilege":"Demo.Use","idleSignOutMinutes":5,"toolboxImage":"registry.example.com/a/b@sha256:abc"`
	set := `{"vcenter":{"host":"vc.example.test","address":""},` + privilege + `,"directAddress":"terminal.example.com:8443"}`
	if in, err := keep(&options{}, set); err != nil || in.o.directAddress != "terminal.example.com:8443" {
		t.Errorf("kept %q, with the error %v", in.o.directAddress, err)
	}
	if in, err := keep(&options{directAddress: "other.example.com"}, set); err != nil || in.o.directAddress != "other.example.com" {
		t.Errorf("with the option: %q, with the error %v", in.o.directAddress, err)
	}
	if in, err := keep(&options{resetSettings: true}, set); err != nil || in.o.directAddress != "" {
		t.Errorf("with --reset-settings: %q, with the error %v", in.o.directAddress, err)
	}
	// An install from before the setting has none to keep.
	if in, err := keep(&options{}, `{"vcenter":{"host":"vc.example.test","address":""},`+privilege+`}`); err != nil || in.o.directAddress != "" {
		t.Errorf("none set: %q, with the error %v", in.o.directAddress, err)
	}
	// One that is not an address is not sent on.
	in, err := keep(&options{}, `{"vcenter":{"host":"vc.example.test","address":""},`+privilege+`,"directAddress":"https://terminal.example.com/"}`)
	says(t, err, "the installed service's directAddress is https://terminal.example.com/, not a host name or an address")
	if in.o.directAddress != "" {
		t.Errorf("kept %q", in.o.directAddress)
	}
}
