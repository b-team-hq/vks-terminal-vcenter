// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import "testing"

// unreadable is the value the cases below want where the reader must say that it cannot tell.
const unreadable = "\x00"

// settingsCases is installed settings, and what each setting reads as. A setting that a case
// does not name reads as nothing.
var settingsCases = []struct {
	name, text string
	want       map[string]string
}{
	// What an installer sends, and what vCenter may keep of it.
	{"JSON, indented", "{\n  \"vcenter\": {\n    \"host\": \"vc.example.com\",\n    \"address\": \"192.0.2.3\",\n    \"caBundle\": \"-----BEGIN CERTIFICATE-----\\nMIIB\\n\"\n  },\n" +
		"  \"supervisor\": {\n    \"endpoint\": \"192.0.2.1\"\n  },\n  \"requiredPrivilege\": \"Demo.Use\",\n  \"idleSignOutMinutes\": 0\n}\n",
		map[string]string{"vcenter.address": "192.0.2.3", "requiredPrivilege": "Demo.Use", "idleSignOutMinutes": "0"}},
	{"JSON, on one line", `{"vcenter":{"host":"a","address":""},"toolboxImage":"registry.example.com:5000/a/b@sha256:abc","idleSignOutMinutes":600}`,
		map[string]string{"toolboxImage": "registry.example.com:5000/a/b@sha256:abc", "idleSignOutMinutes": "600"}},
	{"JSON after blank lines", " \n\t{\"requiredPrivilege\": \"Demo.Use\", \"vcenter\": null}", map[string]string{"requiredPrivilege": "Demo.Use"}},
	{"JSON with nothing", `{}`, nil},
	{"JSON of another shape", `{"vcenter": "x", "requiredPrivilege": ["a"], "toolboxImage": {"a": 1}, "idleSignOutMinutes": true}`,
		map[string]string{"vcenter.address": unreadable, "requiredPrivilege": unreadable, "toolboxImage": unreadable, "idleSignOutMinutes": unreadable}},
	{"JSON cut short", `{"requiredPrivilege": "Demo.Use"`, map[string]string{"*": unreadable}},
	{"JSON, twice", `{"requiredPrivilege": "a"} {"requiredPrivilege": "b"}`, map[string]string{"*": unreadable}},
	{"YAML", "vcenter:\n  host: vc.example.com\n  address: 192.0.2.3\n  caBundle: |\n    -----BEGIN CERTIFICATE-----\n    MIIB\n    -----END CERTIFICATE-----\n" +
		"supervisor:\n  endpoint: 192.0.2.1\nrequiredPrivilege: Demo.Use\ntoolboxImage: registry.example.com:5000/a/b@sha256:abc\nidleSignOutMinutes: 0\n",
		map[string]string{"vcenter.address": "192.0.2.3", "requiredPrivilege": "Demo.Use", "toolboxImage": "registry.example.com:5000/a/b@sha256:abc", "idleSignOutMinutes": "0"}},
	{"YAML as Windows writes it", "---\r\nvcenter:\r\n  address: \"192.0.2.3\"\r\nrequiredPrivilege: 'Demo.Use'\r\n",
		map[string]string{"vcenter.address": "192.0.2.3", "requiredPrivilege": "Demo.Use"}},
	{"YAML with comments", "# settings\n\nvcenter: # of vCenter\n  # its address\n  address: 192.0.2.3 # here\nrequiredPrivilege: \"Demo.Use\" # quoted\nidleSignOutMinutes: 5   #five\n",
		map[string]string{"vcenter.address": "192.0.2.3", "requiredPrivilege": "Demo.Use", "idleSignOutMinutes": "5"}},
	{"YAML without a last new line", "requiredPrivilege: Demo.Use", map[string]string{"requiredPrivilege": "Demo.Use"}},
	{"values that are nothing", "vcenter:\n  address:\nrequiredPrivilege: null\ntoolboxImage: ~\nidleSignOutMinutes: ''\n", nil},
	{"a comment for a value", "requiredPrivilege: # none\nvcenter:\n  address: #none\n", nil},
	{"a vcenter that is nothing", "vcenter: null\nrequiredPrivilege: Demo.Use\n", map[string]string{"requiredPrivilege": "Demo.Use"}},
	{"a flow mapping", "vcenter: {host: vc.example.com, address: 192.0.2.3}\n", map[string]string{"vcenter.address": "192.0.2.3"}},
	{"a flow mapping, quoted", "vcenter: { \"host\": \"a,b\", address: \"192.0.2.3\" } \n", map[string]string{"vcenter.address": unreadable}},
	{"a flow mapping with quoted values", "vcenter: {host: \"a,b\", address: '192.0.2.3'}\n", map[string]string{"vcenter.address": "192.0.2.3"}},
	{"a flow mapping over lines", "vcenter: {host: vc.example.com,\n  address: 192.0.2.3,\n  caBundle: ''}\nidleSignOutMinutes: 5\n",
		map[string]string{"vcenter.address": "192.0.2.3", "idleSignOutMinutes": "5"}},
	{"a flow mapping without an address", "vcenter: {host: vc.example.com}\n", nil},
	// The Supervisor's CAs, as vCenter keeps them: in a literal block.
	{"a CA as vCenter keeps it", "namespace: svc-a\nsupervisor:\n  endpoint: 192.0.2.1\nsupervisorAddress: supervisor.example.com\nsupervisorCA: |-\n  -----BEGIN CERTIFICATE-----\n  MIIB\n  -----END CERTIFICATE-----\n" +
		"toolboxImage: registry.example.com:5000/a/b@sha256:abc\nvcenter:\n  address: \"\"\n  caBundle: |-\n    -----BEGIN CERTIFICATE-----\n    MIIC\n    -----END CERTIFICATE-----\n  host: vc.example.com\n",
		map[string]string{"supervisorAddress": "supervisor.example.com", "supervisorCA": "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----", "toolboxImage": "registry.example.com:5000/a/b@sha256:abc"}},
	{"a CA that ends with a line break", "supervisorCA: |\n  a\n\n   b\n  # c\n\n\nrequiredPrivilege: Demo.Use\n", map[string]string{"supervisorCA": "a\n\n b\n# c\n", "requiredPrivilege": "Demo.Use"}},
	{"a CA at the end, as Windows writes it", "supervisorCA: |-\r\n    a\r\n    b\r\n", map[string]string{"supervisorCA": "a\nb"}},
	{"a CA of no lines", "supervisorCA: |-\nrequiredPrivilege: Demo.Use\n", map[string]string{"requiredPrivilege": "Demo.Use"}},
	{"a CA on its line", "supervisorCA: abc\n", map[string]string{"supervisorCA": "abc"}},
	{"a CA in JSON", `{"supervisorCA": "a\nb", "supervisorAddress": "supervisor.example.com"}`, map[string]string{"supervisorCA": "a\nb", "supervisorAddress": "supervisor.example.com"}},
	{"an empty flow mapping", "vcenter: {}\n", nil},

	// What it does not read, so that an upgrade does not lose a setting without a word.
	{"nothing", "", map[string]string{"*": unreadable}},
	{"only comments", "# nothing\n\n", map[string]string{"*": unreadable}},
	{"not text", "\xff\xff\xff\xff", map[string]string{"*": unreadable}},
	{"a list", "- a\n- b\n", map[string]string{"*": unreadable}},
	{"a sentence", "no settings here", map[string]string{"*": unreadable}},
	{"a tab", "requiredPrivilege: Demo.Use\n\tidleSignOutMinutes: 5\n", map[string]string{"*": unreadable}},
	{"a second document", "requiredPrivilege: Demo.Use\n---\nrequiredPrivilege: Other\n", map[string]string{"*": unreadable}},
	{"an indented first line", "  requiredPrivilege: Demo.Use\n", map[string]string{"*": unreadable}},
	{"a value of several lines", "idleSignOutMinutes: 0\nrequiredPrivilege: >\n  Demo.Use\n", map[string]string{"requiredPrivilege": unreadable, "idleSignOutMinutes": "0"}},
	{"a continued value", "idleSignOutMinutes: 0\nrequiredPrivilege: Demo\n  .Use\n", map[string]string{"requiredPrivilege": unreadable, "idleSignOutMinutes": "0"}},
	{"twice", "idleSignOutMinutes: 0\nidleSignOutMinutes: 5\nrequiredPrivilege: Demo.Use\n", map[string]string{"idleSignOutMinutes": unreadable, "requiredPrivilege": "Demo.Use"}},
	{"an address twice", "vcenter:\n  address: 192.0.2.3\n  address: 192.0.2.4\n", map[string]string{"vcenter.address": unreadable}},
	{"vcenter twice", "vcenter:\n  address: 192.0.2.3\nvcenter:\n  address: 192.0.2.4\n", map[string]string{"vcenter.address": unreadable}},
	{"an address of several lines", "vcenter:\n  address: 192.0.2.3\n    .example.com\n", map[string]string{"vcenter.address": unreadable}},
	{"an address under another key", "vcenter:\n  proxy:\n    address: 192.0.2.9\n  address: 192.0.2.3\n", map[string]string{"vcenter.address": "192.0.2.3"}},
	{"only an address under another key", "vcenter:\n  proxy:\n    address: 192.0.2.9\n", nil},
	{"lines under vcenter that step back", "vcenter:\n    host: a\n  address: 192.0.2.3\n", map[string]string{"vcenter.address": unreadable}},
	{"a vcenter that is a value", "vcenter: 192.0.2.3\n", map[string]string{"vcenter.address": unreadable}},
	{"a vcenter that is a list", "vcenter: [192.0.2.3]\nidleSignOutMinutes: 0\n", map[string]string{"vcenter.address": unreadable, "idleSignOutMinutes": "0"}},
	{"a flow mapping of another shape", "vcenter: {host: a, address: {b: c}}\n", map[string]string{"vcenter.address": unreadable}},
	{"a flow mapping that does not end", "vcenter: {host: a, address: b\nidleSignOutMinutes: 0\n", map[string]string{"vcenter.address": unreadable, "idleSignOutMinutes": "0"}},
	{"a flow mapping with more after it", "vcenter: {address: b} c\n", map[string]string{"vcenter.address": unreadable}},
	{"a flow mapping with an address twice", "vcenter: {address: a, address: b}\n", map[string]string{"vcenter.address": unreadable}},
	{"a flow mapping with an escape", "vcenter: {address: \"a\\tb\"}\n", map[string]string{"vcenter.address": unreadable}},
	{"an escape", "requiredPrivilege: \"Demo\\tUse\"\n", map[string]string{"requiredPrivilege": unreadable}},
	{"a quote in quotes", "requiredPrivilege: 'Demo''Use'\n", map[string]string{"requiredPrivilege": unreadable}},
	{"more after a quoted value", "requiredPrivilege: \"Demo\" .Use\n", map[string]string{"requiredPrivilege": unreadable}},
	{"a value that is a mapping", "requiredPrivilege: Demo: Use\n", map[string]string{"requiredPrivilege": unreadable}},
	{"a value that is a list", "requiredPrivilege: [Demo.Use]\n", map[string]string{"requiredPrivilege": unreadable}},
	{"an anchor", "requiredPrivilege: &p Demo.Use\n", map[string]string{"requiredPrivilege": unreadable}},
	{"an alias", "requiredPrivilege: *p\n", map[string]string{"requiredPrivilege": unreadable}},
	{"a tag", "requiredPrivilege: !!str Demo.Use\n", map[string]string{"requiredPrivilege": unreadable}},
	{"a block scalar", "requiredPrivilege: |\n  Demo.Use\n", map[string]string{"requiredPrivilege": unreadable}},
	{"a block scalar, stripped", "supervisorAddress: |-\n  supervisor.example.com\n", map[string]string{"supervisorAddress": unreadable}},
	{"a CA that is folded", "supervisorCA: >-\n  a\n  b\n", map[string]string{"supervisorCA": unreadable}},
	{"a CA that keeps its line breaks", "supervisorCA: |+\n  a\n", map[string]string{"supervisorCA": unreadable}},
	{"a CA with an indentation given", "supervisorCA: |2\n    a\n", map[string]string{"supervisorCA": unreadable}},
	{"a CA whose lines step back", "supervisorCA: |-\n    a\n  b\n", map[string]string{"supervisorCA": unreadable}},
	{"a CA twice", "supervisorCA: |-\n  a\nsupervisorCA: |-\n  b\n", map[string]string{"supervisorCA": unreadable}},
	{"a CA twice, once on its line", "supervisorCA: a\nsupervisorCA: |-\n  b\n", map[string]string{"supervisorCA": unreadable}},
	{"a CA with a tab under it", "supervisorCA: |-\n\ta\n", map[string]string{"*": unreadable}},
}

func TestInstalledSetting(t *testing.T) {
	for _, c := range settingsCases {
		for _, key := range []string{"requiredPrivilege", "toolboxImage", "idleSignOutMinutes", "vcenter.address", "supervisorAddress", "supervisorCA"} {
			want, named := c.want[key]
			if !named {
				want = c.want["*"]
			}
			got, ok := installedSetting([]byte(c.text), key)
			if !ok {
				got = unreadable
			}
			if got != want {
				t.Errorf("%s: %s reads as %q, want %q (%q is: cannot tell)", c.name, key, got, want, unreadable)
			}
		}
	}
}
