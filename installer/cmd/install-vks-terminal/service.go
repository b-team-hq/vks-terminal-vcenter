// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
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
	in.serviceVersion = packageVersion(in.pkg)
	if !release.Semver.MatchString(in.serviceVersion) {
		return fmt.Errorf("%s is not a Supervisor Service file of %s", packageFile, product)
	}
	return nil
}

// packageVersion is spec.version of the document whose kind is Package, in a Supervisor Service
// file (block-style YAML, as a release writes it); empty if it has none.
func packageVersion(text []byte) string {
	var kind, version string
	spec := false
	report := func() bool { return kind == "Package" && version != "" }
	for _, line := range strings.Split(string(text), "\n") {
		if strings.HasPrefix(line, "---") {
			if report() {
				break
			}
			kind, version, spec = "", "", false
			continue
		}
		if line != "" && line[0] != ' ' && line[0] != '#' {
			spec = strings.HasPrefix(line, "spec:")
		}
		if strings.HasPrefix(line, "kind:") {
			kind = field(line, 1)
		}
		if spec && strings.HasPrefix(line, "  version:") {
			version = field(line, 1)
		}
	}
	if !report() {
		return ""
	}
	return strings.NewReplacer(`"`, "", "'", "").Replace(version)
}

// field is the nth field of line, counted from 0 and separated by blanks; empty if it has none.
func field(line string, n int) string {
	if fields := strings.Fields(line); n < len(fields) {
		return fields[n]
	}
	return ""
}

// packageDefault is the default of a top-level setting in the Supervisor Service file.
func (in *installer) packageDefault(key string) string {
	start := regexp.MustCompile(`^ *` + regexp.QuoteMeta(key) + `: *`)
	for _, line := range strings.Split(string(in.pkg), "\n") {
		if at := start.FindStringIndex(line); at != nil {
			return unquote(line[at[1]:])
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

// addService adds the service, or this version of it, to vCenter, unless it is there.
func (in *installer) addService(ctx context.Context) error {
	v := in.serviceVersion
	content := carvel{base64.StdEncoding.EncodeToString(in.pkg)}
	service, err := in.vc.API(ctx, http.MethodGet, catalogPath, nil)
	if err != nil {
		return err
	}
	if service.OK() {
		has, err := in.vc.API(ctx, http.MethodGet, catalogPath+"/versions/"+url.PathEscape(v), nil)
		if err != nil {
			return err
		}
		if has.OK() {
			in.con.Note("vCenter has version %s of the service", v)
			return nil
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
		return nil
	}
	if service.Code != http.StatusNotFound {
		return fmt.Errorf("reading the service from vCenter: %s", service.Why())
	}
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
	return nil
}

// serviceConfig is the service's values (JSON is YAML), base64.
func (in *installer) serviceConfig() (string, error) {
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
		Privilege  string     `json:"requiredPrivilege,omitempty"`
		Image      string     `json:"toolboxImage,omitempty"`
		Idle       *int       `json:"idleSignOutMinutes,omitempty"`
	}{
		VCenter:    vcenter{in.o.vcenter, in.o.vcAddress, strings.TrimRight(in.trusted, "\n")},
		Supervisor: supervisor{in.sup.Endpoint},
		Privilege:  in.o.privilege,
		Image:      in.o.toolboxImage,
	}
	if in.o.idle != "" {
		n, err := strconv.Atoi(in.o.idle)
		if err != nil {
			return "", fmt.Errorf("--idle-sign-out takes minutes, 0 to 600")
		}
		values.Idle = &n
	}
	var text bytes.Buffer
	e := json.NewEncoder(&text)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(values); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(text.Bytes()), nil
}

var (
	base64Text    = regexp.MustCompile(`^[A-Za-z0-9+/]+=?=?$`)
	threeDigits   = regexp.MustCompile(`^[0-9]{0,3}$`)
	controlOrLine = func(r rune) bool { return r < ' ' || r == 0x7f }
)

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
	value, ok := doc.Parse(record.Body)
	object, isObject := value.(map[string]any)
	config, isText := object["yaml_service_config"].(string)
	if recorded := object["yaml_service_config"]; !ok || !isObject || (!isText && recorded != nil && recorded != false) {
		return errors.New("vCenter's answer about the service is not one this installer knows: nothing changed")
	}
	config = strings.Join(strings.Fields(config), "")
	if config == "" {
		in.con.Note("vCenter keeps no settings for the installed service")
		return nil
	}
	// What is not base64 leaves nothing, which kept cannot read.
	var installed []byte
	if base64Text.MatchString(config) && len(config)%4 == 0 {
		if installed, err = base64.StdEncoding.DecodeString(config); err != nil {
			installed = nil
		}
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

// beginTries is how often, 2 seconds apart, the service is read after an install of the version
// the Supervisor has already, before a report of CONFIGURED is taken for the install's end.
const beginTries = 15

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
		for checking, deleting, notReady := 0, 0, 0; ; {
			answer, err := in.vc.API(ctx, method, path, body)
			if err != nil {
				return nil, err
			}
			switch {
			case answer.OK():
				return nil, nil
			case bytes.Contains(answer.Body, []byte(signatureCheck)) && checking < signatureTries:
				checking++
				in.con.Note("vCenter is still checking the %s (try %d); waiting 20 s", what, checking)
				in.wait(20 * time.Second)
			case bytes.Contains(answer.Body, []byte(namespaceTerminating)) && deleting < terminatingTries:
				if deleting++; deleting == 1 {
					in.con.Note("vCenter is still deleting the vSphere Namespace the service had before: trying again every 10 s, for %d minutes at most",
						terminatingTries*10/60)
				}
				in.wait(10 * time.Second)
			case bytes.Contains(answer.Body, []byte(accountNotReady)) && notReady < notReadyTries:
				if notReady++; notReady == 1 {
					in.con.Note("vCenter is not ready to install the service yet (its service account): trying again every 10 s, for %d minutes at most",
						notReadyTries*10/60)
				}
				in.wait(10 * time.Second)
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

// waitConfigured waits until the Supervisor has configured the service at this version.
func (in *installer) waitConfigured(ctx context.Context) error {
	in.con.Info("Waiting for the Supervisor to configure the service")
	if in.again {
		// Given the version it has, vCenter goes on reporting the service CONFIGURED for some
		// seconds before it begins: a lab's did. That report is from before this install, so the
		// wait first gives vCenter time to begin.
		in.con.Note("The Supervisor has this version already: vCenter takes a moment to begin with it again, so this waits %d s at most for that", beginTries*2)
		for range beginTries {
			status, _, _, err := in.serviceState(ctx)
			if err != nil {
				return err
			}
			if status != "CONFIGURED" {
				break
			}
			in.wait(2 * time.Second)
		}
	}
	return in.untilConfigured(ctx)
}

// serviceState is what vCenter reports of the service on the Supervisor: its status, the version
// it has, and vCenter's messages about it in one line.
func (in *installer) serviceState(ctx context.Context) (status, version, notes string, err error) {
	answer, err := in.vc.API(ctx, http.MethodGet, in.servicePath(), nil)
	if err != nil {
		return "", "", "", err
	}
	value, _ := doc.Parse(answer.Body)
	return doc.Text(doc.At(value, "config_status")), doc.Text(doc.At(value, "current_version")), serviceMessages(value), nil
}

// untilConfigured reads the service until vCenter reports it CONFIGURED at this release's version,
// 15 minutes at most.
func (in *installer) untilConfigured(ctx context.Context) error {
	state, notes, inError := "", "", 0
	for range 90 {
		status, version, said, err := in.serviceState(ctx)
		if err != nil {
			return err
		}
		state = strings.TrimSpace(status + " " + version)
		if notes = said; notes != "" {
			notes = ": " + notes
		}
		switch {
		case state == "CONFIGURED "+in.serviceVersion:
			in.con.Note("configured")
			return nil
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
				return fmt.Errorf("the Supervisor could not configure the service%s", notes)
			}
		default:
			inError = 0
		}
		in.wait(10 * time.Second)
	}
	if state == "" {
		state = "not configured"
	}
	return fmt.Errorf("the service is not configured after 15 minutes (%s%s)", state, notes)
}
