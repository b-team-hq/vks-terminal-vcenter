// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/doc"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/release"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/vsphere"
)

// --- The file to install: from --files DIR, or this release's -------------------------------------

const packageFile = "supervisor-service.yaml"

// ghcr is an image's registry and owner on GitHub's registry, which --registry replaces.
var ghcr = regexp.MustCompile(`ghcr[.]io/[a-z0-9]([-a-z0-9]*[a-z0-9])?/`)

// loadPackage reads the Supervisor Service file to install, and its version.
func (in *installer) loadPackage(ctx context.Context) error {
	var err error
	if in.o.files != "" {
		path := filepath.Join(in.o.files, packageFile)
		text, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("cannot read %s", path)
		}
		in.pkg = text
	} else {
		if version == "" {
			return fmt.Errorf("which release? Use the %s of a GitHub release, or pass --files DIR", me)
		}
		in.con.Info("Downloading %s from %s %s's GitHub release", packageFile, product, version)
		source := release.Source{URL: releases, Product: product, Client: release.Client(in.dialer), Wait: in.wait}
		text, err := source.Fetch(ctx, version, packageFile)
		if err != nil {
			return err
		}
		in.pkg = text
	}
	// With --registry, the images' addresses on the private registry: the same path, without
	// ghcr.io and its owner, and the same digest.
	if registry := in.o.registry; registry != "" {
		in.pkg = ghcr.ReplaceAllLiteral(in.pkg, []byte(registry+"/"))
		if !regexp.MustCompile(regexp.QuoteMeta(registry) + `/[^ "]*@sha256:`).Match(in.pkg) {
			return fmt.Errorf("%s names no image to pull from %s", packageFile, registry)
		}
		in.con.Info("Images from %s", registry)
	}
	// vCenter makes whatever service the file names, at whatever version it gives: so the file is
	// held against this product before vCenter is given it.
	if in.serviceVersion, err = serviceFile(in.pkg); err != nil {
		return fmt.Errorf("%s is not a Supervisor Service file of %s: %v", packageFile, product, err)
	}
	return nil
}

// described is what a document of a Supervisor Service file says it is.
type described struct{ kind, name, refName, version string }

// packageDocuments is the documents of a Supervisor Service file (block-style YAML, as a release
// writes it) that say anything: each one's kind, metadata.name, spec.refName and spec.version.
func packageDocuments(text []byte) []described {
	var (
		all     []described
		d       described
		section string // the top-level key the lines are under
		said    bool
	)
	end := func() {
		if said {
			all = append(all, d)
		}
		d, section, said = described{}, "", false
	}
	value := func(line string) string { return strings.NewReplacer(`"`, "", "'", "").Replace(field(line, 1)) }
	for _, line := range strings.Split(string(text), "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case strings.HasPrefix(line, "---"):
			end()
		case line == "" || line[0] == '#':
		case line[0] != ' ':
			said = true
			if section, _, _ = strings.Cut(line, ":"); section == "kind" {
				d.kind = value(line)
			}
		case section == "metadata" && strings.HasPrefix(line, "  name:"):
			d.name = value(line)
		case section == "spec" && strings.HasPrefix(line, "  refName:"):
			d.refName = value(line)
		case section == "spec" && strings.HasPrefix(line, "  version:"):
			d.version = value(line)
		}
	}
	end()
	return all
}

// serviceFile is the version of the service in a Supervisor Service file of VKS Terminal for
// vCenter: one PackageMetadata of the service's name, and one Package of it, named for its
// version. It fails, with what is wrong, for any other file: another product's, one with a second
// package, or one with anything else in it.
func serviceFile(text []byte) (version string, err error) {
	var pkg, metadata *described
	for _, d := range packageDocuments(text) {
		switch {
		case d.kind == "Package" && pkg == nil:
			pkg = &d
		case d.kind == "PackageMetadata" && metadata == nil:
			metadata = &d
		case d.kind == "Package" || d.kind == "PackageMetadata":
			return "", fmt.Errorf("it has more than one %s", d.kind)
		case d.kind == "":
			return "", errors.New("it has a document that names no kind")
		default:
			return "", fmt.Errorf("it has a %s, which a Supervisor Service file does not", shortText(d.kind))
		}
	}
	switch {
	case pkg == nil:
		return "", errors.New("it has no Package")
	case pkg.refName != serviceID:
		return "", fmt.Errorf("its Package is of %s, not of %s", orNone(pkg.refName), serviceID)
	case !release.Semver.MatchString(pkg.version):
		return "", fmt.Errorf("its Package has no version (%s)", orNone(pkg.version))
	case pkg.name != serviceID+"."+pkg.version:
		return "", fmt.Errorf("its Package is named %s, not %s.%s", orNone(pkg.name), serviceID, pkg.version)
	case metadata == nil:
		return "", fmt.Errorf("it has no PackageMetadata, which names the service %s", serviceID)
	case metadata.name != serviceID:
		return "", fmt.Errorf("its PackageMetadata is of %s, not of %s", orNone(metadata.name), serviceID)
	}
	return pkg.version, nil
}

// shortText is text for a message: its first 80 characters, and no control characters.
func shortText(text string) string {
	text = strings.Map(func(r rune) rune {
		if controlOrLine(r) {
			return ' '
		}
		return r
	}, text)
	if len(text) > 80 {
		text = text[:80] + "…"
	}
	return text
}

// orNone is text for a message, or "nothing" if it is empty.
func orNone(text string) string {
	if text == "" {
		return "nothing"
	}
	return shortText(text)
}

// field is the nth field of line, counted from 0 and separated by blanks; empty if it has none.
func field(line string, n int) string {
	if fields := strings.Fields(line); n < len(fields) {
		return fields[n]
	}
	return ""
}

// packageDefault is the default of a top-level setting in the Supervisor Service file: the value
// on the first line that gives the setting one, as the settings file that the Package carries
// does ("KEY: VALUE"), without blanks or a comment after it. Nothing if the file has no such line,
// or if what follows the key is not a value: a comment, or what a template works out.
func (in *installer) packageDefault(key string) string { return defaultIn(in.pkg, key) }

// defaultIn is packageDefault for the text of a Supervisor Service file.
func defaultIn(file []byte, key string) string {
	start := regexp.MustCompile(`^ *` + regexp.QuoteMeta(key) + `: *`)
	for _, line := range strings.Split(string(file), "\n") {
		if at := start.FindStringIndex(line); at != nil {
			value := strings.TrimSpace(line[at[1]:])
			if !strings.HasPrefix(value, `"`) && !strings.HasPrefix(value, `'`) {
				value, _, _ = strings.Cut(value, " #")
				value = strings.TrimSpace(value)
			}
			if strings.HasPrefix(value, "#") {
				return ""
			}
			return unquote(value)
		}
	}
	return ""
}

// unquote is s without the quotes around it, if it has them.
func unquote(s string) string {
	for _, q := range []string{`"`, `'`} {
		if len(s) >= 2 && strings.HasPrefix(s, q) && strings.HasSuffix(s, q) {
			s = s[1 : len(s)-1]
		}
	}
	return s
}

// imageRepository is image without its digest and its tag: the registry, with its port, and the
// whole path.
func imageRepository(image string) string {
	r, _, _ := strings.Cut(image, "@")
	if last := r[strings.LastIndex(r, "/")+1:]; strings.Contains(last, ":") {
		r = r[:strings.LastIndex(r, ":")]
	}
	return r
}

// imageDigest is what follows the last @ of image.
func imageDigest(image string) string {
	return image[strings.LastIndex(image, "@")+1:]
}

// --- The service ----------------------------------------------------------------------------------

// carvel is how vCenter takes a Supervisor Service file.
type carvel struct {
	Content string `json:"content"`
}

// addService adds the service, or this version of it, to vCenter, unless it is there; and
// activates what is there deactivated, as a --remove that was cut short leaves it: vCenter installs
// only an active version of an active service.
func (in *installer) addService(ctx context.Context) error {
	v := in.serviceVersion
	content := carvel{base64.StdEncoding.EncodeToString(in.pkg)}
	service, err := in.vc.API(ctx, http.MethodGet, catalogPath, nil)
	if err != nil {
		return err
	}
	switch {
	case service.OK():
	case service.Code != http.StatusNotFound:
		return fmt.Errorf("reading the service from vCenter: %s", service.Why())
	default:
		in.con.Info("Adding the service to vCenter, version %s", v)
		in.changing()
		added, err := in.vc.API(ctx, http.MethodPost, "/vcenter/namespace-management/supervisor-services",
			map[string]any{"carvel_spec": map[string]any{"version_spec": content}})
		if err != nil {
			return err
		}
		if !added.OK() {
			return fmt.Errorf("vCenter refused the service: %s", added.Why())
		}
		in.catalog = in.pkg
		return nil
	}
	if err := in.activate(ctx, catalogPath, "the service", service); err != nil {
		return err
	}
	at := catalogPath + "/versions/" + url.PathEscape(v)
	has, err := in.vc.API(ctx, http.MethodGet, at, nil)
	if err != nil {
		return err
	}
	switch {
	case has.OK():
		in.con.Note("vCenter has version %s of the service", v)
		// The Supervisor installs the file vCenter has for the version, whatever this run was given.
		in.catalog = versionFile(has)
		return in.activate(ctx, at, "version "+v+" of the service", has)
	case has.Code != http.StatusNotFound:
		// Not known to be missing: adding it again is not what an answer like this asks for.
		return fmt.Errorf("reading version %s of the service from vCenter: %s", v, has.Why())
	}
	in.con.Info("Adding version %s of the service to vCenter", v)
	in.changing()
	added, err := in.vc.API(ctx, http.MethodPost, catalogPath+"/versions", map[string]any{"carvel_spec": content})
	if err != nil {
		return err
	}
	if !added.OK() {
		return fmt.Errorf("vCenter refused the version: %s", added.Why())
	}
	in.catalog = in.pkg
	return nil
}

// versionFile is the Supervisor Service file that vCenter has for a version of the service, from
// its answer about that version (content, base64): nothing if the answer does not give one that
// can be read.
func versionFile(record vsphere.Answer) []byte {
	value, _ := doc.Parse(record.Body)
	content, _ := doc.At(value, "content").(string)
	file, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(content), ""))
	if err != nil || len(file) == 0 {
		return nil
	}
	return file
}

// activate activates the service, or a version of it (what), at path in vCenter, if record, which
// is vCenter's answer about it, says that it is deactivated.
func (in *installer) activate(ctx context.Context, path, what string, record vsphere.Answer) error {
	value, _ := doc.Parse(record.Body)
	if _, isObject := value.(map[string]any); !isObject {
		return fmt.Errorf("vCenter's answer about %s is not one this installer knows: %s", what, record.Head(300))
	}
	if doc.Text(doc.At(value, "state")) != "DEACTIVATED" {
		return nil
	}
	in.con.Info("Activating %s in vCenter, where it is deactivated", what)
	in.changing()
	activated, err := in.vc.API(ctx, http.MethodPatch, path+"?action=activate", nil)
	if err != nil {
		return err
	}
	if !activated.OK() {
		return fmt.Errorf("vCenter refused to activate %s: %s", what, activated.Why())
	}
	return nil
}

// serviceConfig is the service's values (JSON is YAML), base64: what an install sends.
func (in *installer) serviceConfig() (string, error) {
	text, err := in.serviceValues()
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(text), nil
}

// serviceValues is the service's values, as JSON: what this run's options, and the settings it
// keeps from the last install, come to.
func (in *installer) serviceValues() ([]byte, error) {
	type vcenter struct {
		Host     string `json:"host"`
		Address  string `json:"address"`
		CABundle string `json:"caBundle"`
	}
	type supervisor struct {
		Endpoint string `json:"endpoint"`
	}
	values := struct {
		VCenter    vcenter    `json:"vcenter"`
		Supervisor supervisor `json:"supervisor"`
		SupAt      string     `json:"supervisorAddress,omitempty"`
		SupCA      string     `json:"supervisorCA,omitempty"`
		Privilege  string     `json:"requiredPrivilege,omitempty"`
		Image      string     `json:"toolboxImage,omitempty"`
		Idle       *int       `json:"idleSignOutMinutes,omitempty"`
	}{
		VCenter:    vcenter{in.o.vcenter, in.o.vcAddress, strings.TrimRight(in.trusted, "\n")},
		Supervisor: supervisor{in.sup.Endpoint},
		SupAt:      in.o.supervisorAddress,
		SupCA:      strings.TrimRight(in.o.supervisorCAs, "\n"),
		Privilege:  in.o.privilege,
		Image:      in.o.toolboxImage,
	}
	if in.o.idle != "" {
		n, err := strconv.Atoi(in.o.idle)
		if err != nil {
			return nil, fmt.Errorf("--idle-sign-out takes minutes, 0 to 600")
		}
		values.Idle = &n
	}
	var text bytes.Buffer
	e := json.NewEncoder(&text)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(values); err != nil {
		return nil, err
	}
	return text.Bytes(), nil
}

var (
	base64Text    = regexp.MustCompile(`^[A-Za-z0-9+/]+=?=?$`)
	threeDigits   = regexp.MustCompile(`^[0-9]{0,3}$`)
	controlOrLine = func(r rune) bool { return r < ' ' || r == 0x7f }
)

// settingsOf is the settings that vCenter keeps for the installed service, from its answer about
// the service. known is false if the answer is not one this installer knows, and none is true if
// vCenter keeps no settings. Settings that are not base64 come back empty: nothing can be read
// from them.
func settingsOf(record vsphere.Answer) (installed []byte, none, known bool) {
	value, ok := doc.Parse(record.Body)
	object, isObject := value.(map[string]any)
	config, isText := object["yaml_service_config"].(string)
	if recorded := object["yaml_service_config"]; !ok || !isObject || (!isText && recorded != nil && recorded != false) {
		return nil, false, false
	}
	config = strings.Join(strings.Fields(config), "")
	if config == "" {
		return nil, true, true
	}
	if base64Text.MatchString(config) && len(config)%4 == 0 {
		if decoded, err := base64.StdEncoding.DecodeString(config); err == nil {
			installed = decoded
		}
	}
	return installed, false, true
}

// keepSettings: on an upgrade, the settings given at the last install or upgrade that this run
// does not give again are kept, rather than reset to the new version's defaults without a word.
// The toolbox image is kept only if it comes from another repository than the new version's: one
// from the same repository may be the last version's default, so it moves, after asking. record is
// what vCenter answered about the installed service.
func (in *installer) keepSettings(record vsphere.Answer) error {
	var err error
	if in.o.resetSettings {
		in.con.Note("--reset-settings: this run's options and the new version's defaults only")
		return nil
	}
	installed, none, known := settingsOf(record)
	switch {
	case !known:
		return errors.New("vCenter's answer about the service is not one this installer knows: nothing changed")
	case none:
		in.con.Note("vCenter keeps no settings for the installed service")
		return nil
	}
	// kept is the installed service's key. If it cannot be read, the run ends here, with nothing
	// changed, rather than reset it without a word.
	kept := func(key, option string) (string, error) {
		v, ok := installedSetting(installed, key)
		if !ok || strings.ContainsFunc(v, controlOrLine) {
			return "", fmt.Errorf("cannot read %s in the settings vCenter keeps for the installed service, so an upgrade could lose it. "+
				"Nothing changed. Pass %s to set it, or --reset-settings, with every option you need, to start from this version's defaults.", key, option)
		}
		return v, nil
	}
	if in.o.vcAddress == "" {
		v, err := kept("vcenter.address", "--vcenter-address")
		if err != nil {
			return err
		}
		if v != "" {
			in.o.vcAddress = v
			in.con.Note("keeping --vcenter-address %s from the last install (--reset-settings drops it)", v)
		}
	}
	if in.o.privilege == "" {
		d := in.packageDefault("requiredPrivilege")
		v, err := kept("requiredPrivilege", "--privilege")
		if err != nil {
			return err
		}
		if v != "" && v != d {
			in.o.privilege = v
			in.con.Note("keeping --privilege %s from the last install (this version's default: %s)", v, d)
		}
	}
	if in.o.idle == "" {
		d := in.packageDefault("idleSignOutMinutes")
		v, err := kept("idleSignOutMinutes", "--idle-sign-out")
		if err != nil {
			return err
		}
		if !threeDigits.MatchString(v) {
			return fmt.Errorf("the installed service's idleSignOutMinutes is %s, not minutes: nothing changed. Pass --idle-sign-out.", v)
		}
		if v != "" && v != d {
			in.o.idle = v
			in.con.Note("keeping --idle-sign-out %s from the last install (this version's default: %s)", v, d)
		}
	}
	if in.o.toolboxImage != "" {
		return nil
	}
	d := in.packageDefault("toolboxImage")
	v, err := kept("toolboxImage", "--toolbox-image")
	if err != nil || v == "" {
		return err
	}
	switch {
	case !digest.MatchString(v):
		in.con.Note("not keeping the users' toolbox image %s, which has no digest: it becomes %s", v, d)
	case imageRepository(v)+"@"+imageDigest(v) == imageRepository(d)+"@"+imageDigest(d):
		// the new version's default already
	case imageRepository(v) != imageRepository(d):
		in.o.toolboxImage = v
		in.con.Note("keeping --toolbox-image %s from the last install (this version's default: %s)", v, d)
	default:
		move, err := in.con.Ask(fmt.Sprintf("The users' toolbox image is %s. Move it to this version's %s? (Pass --toolbox-image to choose.)", v, d))
		if err != nil {
			return err
		}
		if move {
			in.con.Note("moving the users' toolbox image from %s to %s", v, d)
		} else {
			in.o.toolboxImage = v
			in.con.Note("keeping --toolbox-image %s", v)
		}
	}
	return nil
}

// What vCenter says when it refuses an install because the vSphere Namespace the service had before
// is not deleted yet ("The namespace (svc-...) is in terminating status. Please wait for the
// namespace to be fully deleted before attempting to install the service again."), and how often
// the install is tried again then, 10 seconds apart.
const (
	namespaceTerminating = "is in terminating status"
	terminatingTries     = 60
)

// What vCenter says when it refuses an install because a version just added does not have its
// signature check recorded yet, and how often the install is tried again then, 20 seconds apart.
const (
	signatureCheck = "signature verification"
	signatureTries = 9
)

// errorTries is how often the service is read again while vCenter reports it in ERROR after an
// install or an upgrade, 10 seconds apart: an ERROR in the first moments can pass by itself.
const errorTries = 6

// unreadTries is how many times in a row the state of the service may fail to be read while a run
// waits for it, 10 s apart, before the run gives up: a vCenter that is busy answers again.
const unreadTries = 6

// What vCenter says when it refuses an install because it is not ready for the service yet ("Failed
// to create Supervisor Service (...) version (...) on cluster (...). The service account is not
// ready. Please try again later."), and how often the install is tried again then, 10 seconds apart.
const (
	accountNotReady = "The service account is not ready"
	notReadyTries   = 30
)

// installService installs the service on the Supervisor, or upgrades it there.
func (in *installer) installService(ctx context.Context) error {
	v := in.serviceVersion
	config, err := in.serviceConfig()
	if err != nil {
		return err
	}
	path := strings.TrimSuffix(in.servicePath(), "/"+serviceID)
	installed, err := in.vc.API(ctx, http.MethodGet, in.servicePath(), nil)
	if err != nil {
		return err
	}
	// send sends the request until vCenter takes it, and gives the answer if vCenter refuses it. Three
	// refusals pass with time, and are tried again: a version just added may not have its signature
	// check recorded yet; vCenter installs the service again only once the vSphere Namespace it had
	// before is deleted, which takes minutes after an uninstall, and longer than the Supervisor takes
	// to stop showing it; and a vCenter that was given the service only a moment ago can say that it
	// is not ready for it, and to try again later.
	send := func(method, path string, body any, what string) (refusal *vsphere.Answer, err error) {
		// Each refusal is tried again a number of times, and for no longer than those tries' waits
		// add up to: a vCenter that is slow to answer does not stretch them.
		checking, deleting, notReady := &retries{tries: signatureTries, pause: 20 * time.Second},
			&retries{tries: terminatingTries, pause: 10 * time.Second}, &retries{tries: notReadyTries, pause: 10 * time.Second}
		for {
			answer, err := in.vc.API(ctx, method, path, body)
			if err != nil {
				return nil, err
			}
			switch {
			case answer.OK():
				return nil, nil
			case bytes.Contains(answer.Body, []byte(signatureCheck)) && checking.again():
				in.con.Note("vCenter is still checking the %s (try %d); waiting 20 s", what, checking.n)
				in.wait(checking.pause)
			case bytes.Contains(answer.Body, []byte(namespaceTerminating)) && deleting.again():
				if deleting.n == 1 {
					in.con.Note("vCenter is still deleting the vSphere Namespace the service had before: trying again every 10 s, for %d minutes at most",
						terminatingTries*10/60)
				}
				in.wait(deleting.pause)
			case bytes.Contains(answer.Body, []byte(accountNotReady)) && notReady.again():
				if notReady.n == 1 {
					in.con.Note("vCenter is not ready to install the service yet (its service account): trying again every 10 s, for %d minutes at most",
						notReadyTries*10/60)
				}
				in.wait(notReady.pause)
			default:
				return &answer, nil
			}
		}
	}
	in.changing()
	if installed.OK() {
		in.con.Info("Upgrading the service on the Supervisor to %s", v)
		refusal, err := send(http.MethodPut, in.servicePath(), struct {
			Version    string `json:"version"`
			Config     string `json:"yaml_service_config"`
			Unverified bool   `json:"accept_unverified_service"`
		}{v, config, true}, "new version")
		if err != nil || refusal == nil {
			return err
		}
		if bytes.Contains(refusal.Body, []byte("not compatible")) {
			return fmt.Errorf("vCenter refused the upgrade to %s: it upgrades only to a newer version than the installed one "+
				"(a pre-release, such as 1.2.0-rc.1, is older than 1.2.0). Remove it first to go back to an older version.", v)
		}
		return fmt.Errorf("vCenter refused the upgrade: %s", refusal.Why())
	}
	if installed.Code != http.StatusNotFound {
		return fmt.Errorf("reading the service on the Supervisor: %s", installed.Why())
	}
	in.con.Info("Installing the service on the Supervisor")
	refusal, err := send(http.MethodPost, path, struct {
		Service    string `json:"supervisor_service"`
		Version    string `json:"version"`
		Config     string `json:"yaml_service_config"`
		Unverified bool   `json:"accept_unverified_service"`
	}{serviceID, v, config, true}, "service")
	if err != nil || refusal == nil {
		return err
	}
	return fmt.Errorf("vCenter refused the install: %s", refusal.Why())
}

// serviceMessages is what vCenter says about a service on a Supervisor, in one line: the text of
// each of its messages ({"severity": ..., "details": {"default_message": ...}}), or the messages as
// they came if they are not of that shape.
func serviceMessages(service any) string {
	messages := doc.List(doc.At(service, "messages"))
	var texts []string
	for _, message := range messages {
		text := doc.Text(doc.At(message, "details", "default_message"))
		if text == "" {
			text = doc.Text(doc.At(message, "default_message"))
		}
		if text != "" {
			texts = append(texts, text)
		}
	}
	if len(texts) == 0 && len(messages) > 0 {
		raw, _ := json.Marshal(messages)
		return string(raw)
	}
	return strings.Join(texts, "; ")
}

// waitConfigured waits until vCenter reports the service CONFIGURED at this release's version, 15
// minutes at most. That report alone does not say that this install's settings are in place: given
// the version it has, vCenter goes on reporting CONFIGURED for some seconds before it begins. What
// says so is waitApplied, which follows.
func (in *installer) waitConfigured(ctx context.Context) error {
	in.con.Info("Waiting for the Supervisor to configure the service")
	return in.untilConfigured(ctx)
}

// serviceState is what vCenter reports of the service on the Supervisor: its status, the version
// it has, and vCenter's messages about it in one line. vCenter does not find a service that it has
// just been told to install, for a moment: that is the service not configured yet, and nothing to
// say.
//
// why is why vCenter's answer says nothing of that, if it does not: lasting is whether asking again
// cannot help, as when vCenter refuses this user the answer.
func (in *installer) serviceState(ctx context.Context) (status, version, notes, why string, lasting bool) {
	answer, err := in.vc.API(ctx, http.MethodGet, in.servicePath(), nil)
	switch {
	case err != nil:
		return "", "", "", err.Error(), false
	case answer.Code == http.StatusNotFound:
		return "", "", "", "", false
	case !answer.OK():
		return "", "", "", answer.Why(), answer.Code == http.StatusUnauthorized || answer.Code == http.StatusForbidden
	}
	value, _ := doc.Parse(answer.Body)
	if _, isObject := value.(map[string]any); !isObject {
		return "", "", "", "an answer that is not one this installer knows", true
	}
	return doc.Text(doc.At(value, "config_status")), doc.Text(doc.At(value, "current_version")), serviceMessages(value), "", false
}

// untilConfigured reads the service until vCenter reports it CONFIGURED at this release's version,
// 15 minutes at most. What vCenter refuses this user ends it at once, and so does a state that
// cannot be read for a minute: neither is the service being configured.
func (in *installer) untilConfigured(ctx context.Context) error {
	state, notes, inError, unread := "", "", 0, 0
	configured, err := in.poll(ctx, 90, 10*time.Second, func() (bool, error) {
		status, version, said, why, lasting := in.serviceState(ctx)
		if why != "" {
			if unread++; lasting || unread >= unreadTries {
				return false, fmt.Errorf("the service was sent to the Supervisor, and vCenter does not say how it is there: %s. "+
					"Once vCenter answers, --status shows it, and running this again finishes it", why)
			}
			return false, nil
		}
		unread = 0
		state = strings.TrimSpace(status + " " + version)
		if notes = said; notes != "" {
			notes = ": " + notes
		}
		switch {
		case state == "CONFIGURED "+in.serviceVersion:
			return true, nil
		case strings.HasPrefix(status, "ERROR"):
			// vCenter can report a service in ERROR for a moment, before the Supervisor has taken up
			// what it was just given: only an ERROR that stays ends the run.
			if inError++; inError == 1 {
				why := ""
				if notes != "" {
					why = " (" + strings.TrimPrefix(notes, ": ") + ")"
				}
				in.con.Note("vCenter reports the service in ERROR%s: that can pass, so this waits %d s more before it gives up", why, errorTries*10)
			}
			if inError > errorTries {
				return false, fmt.Errorf("the Supervisor could not configure the service%s", notes)
			}
		default:
			inError = 0
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	if !configured {
		if state == "" {
			state = "not configured"
		}
		return fmt.Errorf("the service is not configured after 15 minutes (%s%s)", state, notes)
	}
	in.con.Note("configured")
	return nil
}

// --- Whether the Supervisor runs the server with the settings this install sent --------------------

// settingsAnnotation is the annotation of the server's pods that holds the SHA-256 of the settings
// they run with: the service's package gives it to the Deployment's pod template, so that a change
// of the settings makes a new pod.
const settingsAnnotation = "vks-terminal-vcenter.b-team-hq.github.io/settings"

// applied is whether the Supervisor runs the server with the settings this install sent. vCenter's
// report of CONFIGURED does not say so by itself. What does is what the Supervisor has: the
// server's settings, as the package rendered them from what vCenter was sent, with the package's
// defaults for the settings an install can give and this one did not; a Deployment whose pods are
// made for exactly those settings; and those pods there and available, with none of another making
// left.
//
// unmet is what is not so, and empty if everything is; lasting is whether asking again cannot
// help, as when the Supervisor refuses this user the answer.
func (in *installer) applied(ctx context.Context) (unmet string, lasting bool) {
	text, err := in.serviceValues()
	if err != nil {
		return err.Error(), true
	}
	sent, _ := doc.Parse(text)
	read := func(path, what string) (value any, unmet string, lasting bool) {
		answer, ok := in.kube.Get(ctx, path)
		switch {
		case !ok:
			return nil, fmt.Sprintf("%s could not be read: %s", what, answer.Why()), !answer.Unsure()
		case answer.Code == http.StatusNotFound:
			return nil, what + " is not there", false
		}
		value, _ = doc.Parse(answer.Body)
		if doc.Text(doc.At(value, "metadata", "name")) == "" {
			return nil, "the Supervisor's answer about " + what + " is not one this installer knows", true
		}
		return value, "", false
	}
	settings, unmet, lasting := read("/api/v1/namespaces/"+in.ns+"/configmaps/"+serviceName+"-settings", "the server's settings (configmaps/"+serviceName+"-settings)")
	if unmet != "" {
		return unmet, lasting
	}
	rendered, isText := doc.At(settings, "data", "settings.json").(string)
	has, ok := doc.Parse([]byte(rendered))
	if !isText || !ok {
		return "the server's settings (configmaps/" + serviceName + "-settings) have no settings.json that can be read", false
	}
	if differs := covers(sent, has, ""); differs != "" {
		return "the server's settings are not this install's yet: " + differs, false
	}
	// A setting that this install did not send is the package's default once the Supervisor has
	// taken the install up. Until then the server can still run with the one from before, as after
	// --reset-settings: so the default is held against what the server has too. It is the one in
	// the Supervisor Service file that vCenter has for this version, which is this run's only if
	// this run added the version; one that cannot be read there is not held against anything.
	for _, key := range optionalSettings {
		d := defaultIn(in.catalog, key)
		if doc.At(sent, key) != nil || d == "" {
			continue
		}
		switch want, got, same, plain := held(d, doc.At(has, key)); {
		case same:
		case !plain:
			return "the server's settings are not this install's yet: " + key + " is not this version's default, which this install leaves it at", false
		default:
			return fmt.Sprintf("the server's settings are not this install's yet: %s is %s, not this version's default, %s", key, orNone(got), orNone(want)), false
		}
	}
	// supervisorAddress and supervisorCA are off unless an install sends them, in every version:
	// one that the server's settings still have from before, as after --reset-settings, is not
	// this install's.
	for _, key := range []string{"supervisorAddress", "supervisorCA"} {
		if _, got, _, plain := held("", doc.At(has, key)); doc.At(sent, key) == nil && (got != "" || !plain) {
			return "the server's settings are not this install's yet: " + key + " is still set, which this install leaves off", false
		}
	}
	deployment, unmet, lasting := read("/apis/apps/v1/namespaces/"+in.ns+"/deployments/"+serviceName, "the server's Deployment")
	if unmet != "" {
		return unmet, lasting
	}
	sum := sha256.Sum256([]byte(rendered))
	if made := doc.Text(doc.At(deployment, "spec", "template", "metadata", "annotations", settingsAnnotation)); made != hex.EncodeToString(sum[:]) {
		return "the server's Deployment does not make its pods for these settings yet", false
	}
	count := func(path ...any) int64 {
		n, _ := strconv.ParseInt(doc.Text(doc.At(deployment, path...)), 10, 64)
		return n
	}
	want := int64(1)
	if doc.At(deployment, "spec", "replicas") != nil {
		want = count("spec", "replicas")
	}
	updated, available := count("status", "updatedReplicas"), count("status", "availableReplicas")
	switch {
	case count("status", "observedGeneration") < count("metadata", "generation"):
		return "the Supervisor has not taken up the server's Deployment as it is now", false
	case updated < want || available < updated:
		return fmt.Sprintf("the server's pod for these settings is not running yet (%d of %d available)", min(available, updated), want), false
	case count("status", "replicas") > updated:
		return "the server's pod from before is still there", false
	}
	return "", false
}

// covers is whether has holds everything that sent does, with the same values: it gives the first
// setting that it does not, with what it holds instead, and nothing if it holds them all. What the
// package adds by itself, such as its defaults, is not held against anything here: applied holds
// the defaults of optionalSettings against it. A setting that was sent empty is one that may be
// missing.
func covers(sent, has any, at string) (differs string) {
	if object, isObject := sent.(map[string]any); isObject {
		keys := make([]string, 0, len(object))
		for key := range object {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			path := key
			if at != "" {
				path = at + "." + key
			}
			if differs := covers(object[key], doc.At(has, key), path); differs != "" {
				return differs
			}
		}
		return ""
	}
	switch want, got, same, plain := held(sent, has); {
	case same:
		return ""
	case !plain:
		return at + " is not what this install sent"
	default:
		return fmt.Sprintf("%s is %s, not %s", at, orNone(got), orNone(want))
	}
}

// optionalSettings are the settings that an install sends only if an option gives them, or if it
// keeps them from the last install: without them the package uses its defaults.
var optionalSettings = []string{"idleSignOutMinutes", "requiredPrivilege", "toolboxImage"}

// held is one setting, as it should be, against what the server has for it: whether they are the
// same, and both as text for a message. plain is whether they can be said in one: neither is long,
// or of several lines, or something other than a text or a number. A setting that should be empty
// is one that may be missing.
func held(should, has any) (want, got string, same, plain bool) {
	said := func(v any) (string, bool) {
		switch v := v.(type) {
		case nil:
			return "", true
		case string:
			return v, true
		case json.Number:
			return v.String(), true
		}
		return "", false
	}
	want, _ = said(should)
	got, plain = said(has)
	same = plain && got == want
	plain = plain && len(want) <= 80 && len(got) <= 80 && !strings.ContainsFunc(want+got, controlOrLine)
	return want, got, same, plain
}

// waitApplied waits until the Supervisor runs the server with the settings this install sent, 15
// minutes at most. An install that changes nothing finds that at once. It comes before the plugin
// server is looked for: the server that answers then is the one this install made.
func (in *installer) waitApplied(ctx context.Context) error {
	unmet, said := "", false
	in.ns = ""
	done, err := in.poll(ctx, 180, 5*time.Second, func() (bool, error) {
		var lasting bool
		if in.ns == "" {
			var err error
			if in.ns, err = in.serviceNamespace(ctx); err != nil {
				return false, err
			}
		}
		switch {
		case in.ns == "":
			unmet = "the service has no vSphere Namespace on the Supervisor yet"
		default:
			unmet, lasting = in.applied(ctx)
		}
		switch {
		case unmet == "":
			return true, nil
		case lasting:
			return false, fmt.Errorf("the service is installed, and whether the Supervisor runs the server with this install's settings could not be checked: %s", unmet)
		}
		if !said {
			in.con.Info("Waiting for the Supervisor to run the server with this install's settings")
			in.con.Note("%s", unmet)
			said = true
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	if !done {
		return fmt.Errorf("the Supervisor does not run the server with this install's settings after 15 minutes: %s", unmet)
	}
	if said {
		in.con.Note("it does")
	}
	return nil
}
