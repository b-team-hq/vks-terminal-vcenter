// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/doc"
)

// installedSetting is a setting in the configuration vCenter recorded for the installed service
// (JSON as this installer sends it, or YAML): requiredPrivilege, toolboxImage, idleSignOutMinutes
// or vcenter.address. It is empty if the configuration has none; ok is false if it cannot tell.
//
// vCenter keeps what an install sent as YAML of its own writing, with a value of several lines in
// a literal block ("|-" or "|", and its lines under it). supervisorCA is such a value, and the
// only setting that is read from a block: its certificates are written back as they were read.
//
// It is not a YAML parser, on purpose. It reads YAML with each setting on a line of its own, and
// its value there too (vcenter may also be a flow mapping, {host: a, address: b}; a name under
// vcenter may be in quotes), and takes anything else for unreadable: a parser would read a folded or continued value, an anchor or a
// second document, and this installer would then keep a value that it does not write back the
// same way. Refusing is safe: the run ends with nothing changed, and says which option to pass.
func installedSetting(installed []byte, key string) (value string, ok bool) {
	if bytes.HasPrefix(bytes.TrimLeft(installed, " \t\n\v\f\r"), []byte("{")) {
		return jsonSetting(installed, key)
	}
	return yamlSetting(string(installed), key)
}

func jsonSetting(installed []byte, key string) (string, bool) {
	value, ok := doc.Parse(installed)
	if !ok {
		return "", false
	}
	for _, name := range strings.Split(key, ".") {
		switch object := value.(type) {
		case map[string]any:
			value = object[name]
		case nil:
		default:
			return "", false
		}
	}
	switch value := value.(type) {
	case nil:
		return "", true
	case string:
		return value, true
	case json.Number:
		return value.String(), true
	}
	return "", false
}

// The lines and values of YAML that yamlSetting reads. They match as POSIX's do: the leftmost
// match, and the longest there.
var (
	blankLine   = regexp.MustCompilePOSIX(`^ *(#.*)?$`)
	firstMarker = regexp.MustCompilePOSIX(`^--- *$`)
	topLine     = regexp.MustCompilePOSIX(`^[A-Za-z][A-Za-z0-9_-]*:( |$)`)
	// A line under vcenter: a name, plain or in quotes, and its value.
	nestedLine = regexp.MustCompilePOSIX(`^ +("[A-Za-z][A-Za-z0-9_-]*"|'[A-Za-z][A-Za-z0-9_-]*'|[A-Za-z][A-Za-z0-9_-]*):( |$)`)

	doubleQuoted = regexp.MustCompilePOSIX(`^"[^"\\]*" *( #.*)?$`)
	singleQuoted = regexp.MustCompilePOSIX(`^'[^']*' *( #.*)?$`)
	comment      = regexp.MustCompilePOSIX(` +#.*`)
	plainStart   = regexp.MustCompilePOSIX(`^[A-Za-z0-9~_.:/-]`)

	// A literal block's start: what follows a top-level name whose value is the lines under it.
	literalStart = regexp.MustCompilePOSIX(`^ *\|-? *$`)

	flowStart  = regexp.MustCompilePOSIX(`^ *{`)
	flowOpen   = regexp.MustCompilePOSIX(`^ *{ *`)
	flowClosed = regexp.MustCompilePOSIX(`^} *$`)
	flowKey    = regexp.MustCompilePOSIX(`^[A-Za-z][A-Za-z0-9_-]*: *`)
	flowDouble = regexp.MustCompilePOSIX(`^"([^"\\]|\\.)*"`)
	flowSingle = regexp.MustCompilePOSIX(`^'([^']|'')*'`)
	flowPlain  = regexp.MustCompilePOSIX(`^[^][,{}"'#]*`)
	flowComma  = regexp.MustCompilePOSIX(`^ *, *`)
	flowEnd    = regexp.MustCompilePOSIX(`^ *}`)
)

// yamlReader reads one setting.
type yamlReader struct {
	key   string
	value string
	found int  // how many times the setting was found
	whole bool // the line before had the setting's whole value: a deeper line would be more of it
}

// scalar is the value written in s, the rest of a line: plain, or quoted without escapes. ok is
// false for anything else.
func scalar(s string) (value string, ok bool) {
	s = strings.TrimLeft(s, " ")
	switch {
	case strings.HasPrefix(s, `"`):
		if !doubleQuoted.MatchString(s) {
			return "", false
		}
		s = s[1:]
		return s[:strings.IndexByte(s, '"')], true
	case strings.HasPrefix(s, `'`):
		if !singleQuoted.MatchString(s) {
			return "", false
		}
		s = s[1:]
		return s[:strings.IndexByte(s, '\'')], true
	case strings.HasPrefix(s, "#"):
		return "", true
	}
	if at := comment.FindStringIndex(s); at != nil {
		s = s[:at[0]]
	}
	s = strings.TrimRight(s, " ")
	if (s != "" && !plainStart.MatchString(s)) || strings.Contains(s, ": ") {
		return "", false
	}
	if s == "null" || s == "~" {
		return "", true
	}
	return s, true
}

// take takes s for the setting's value. It fails if s is not a scalar, or the setting was found
// before.
func (r *yamlReader) take(s string) bool {
	r.found++
	if r.found > 1 {
		return false
	}
	value, ok := scalar(s)
	r.value, r.whole = value, true
	return ok
}

// mapping reads vcenter as a flow mapping, its lines joined, for its address.
func (r *yamlReader) mapping(s string) bool {
	s = s[len(flowOpen.FindString(s)):]
	for !flowClosed.MatchString(s) {
		key := flowKey.FindString(s)
		if key == "" {
			return false
		}
		s = s[len(key):]
		name, _, _ := strings.Cut(key, ":")
		value := flowDouble.FindString(s)
		if value == "" {
			value = flowSingle.FindString(s)
		}
		if value == "" {
			value = flowPlain.FindString(s)
		}
		if name == "address" && !r.take(value) {
			return false
		}
		s = s[len(value):]
		if comma := flowComma.FindString(s); comma != "" {
			s = s[len(comma):]
		} else if !flowEnd.MatchString(s) {
			return false
		}
		s = strings.TrimLeft(s, " ")
	}
	return true
}

func yamlSetting(text, key string) (string, bool) {
	r := &yamlReader{key: key}
	nested := key == "vcenter.address" // the one setting that is under another
	var (
		seen   bool   // a top-level line was read
		top    string // its name
		flow   string // vcenter's flow mapping, so far
		indent int    // of the lines under vcenter

		// The setting as a literal block: whether its lines are being read, whether it was one,
		// how far its lines are indented, the lines, and whether it ends with a line break ("|").
		inBlock, literal bool
		blockIndent      int
		block            []string
		lineBreak        bool
	)
	// done reads the flow mapping that the lines so far make up, if any.
	done := func() bool {
		whole := flow
		flow = ""
		return whole == "" || r.mapping(whole)
	}
	lines := strings.Split(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		if inBlock {
			// The block's lines are all indented as its first one is, or more, and it ends at a
			// line that is not indented. An empty line is one of its lines.
			depth := len(line) - len(strings.TrimLeft(line, " "))
			switch {
			case strings.Trim(line, " ") == "":
				block = append(block, "")
				continue
			case depth > 0:
				if blockIndent == 0 {
					blockIndent = depth
				}
				if depth < blockIndent {
					return "", false
				}
				block = append(block, line[blockIndent:])
				continue
			}
			inBlock = false
		}
		switch {
		case blankLine.MatchString(line) || (i == 0 && firstMarker.MatchString(line)):
		case topLine.MatchString(line):
			if !done() {
				return "", false
			}
			var rest string
			top, rest, _ = strings.Cut(line, ":")
			seen, r.whole, indent = true, false, 0
			if top == key && key == "supervisorCA" && literalStart.MatchString(rest) {
				if r.found++; r.found > 1 {
					return "", false
				}
				inBlock, literal, lineBreak = true, true, !strings.Contains(rest, "-")
				continue
			}
			if top == key && !r.take(rest) {
				return "", false
			}
			if top == "vcenter" && nested {
				if flowStart.MatchString(rest) {
					flow = rest
				} else if value, ok := scalar(rest); !ok || value != "" {
					return "", false
				}
			}
		case strings.HasPrefix(line, " ") && seen:
			// A line under a top-level one. One under a value that was read would be more of
			// that value.
			depth := len(line) - len(strings.TrimLeft(line, " "))
			switch {
			case top == key:
				return "", false
			case top != "vcenter" || !nested:
			case flow != "":
				flow += line
			default:
				if indent == 0 {
					indent = depth
				}
				if depth < indent || (depth > indent && r.whole) {
					return "", false
				}
				if depth > indent {
					continue
				}
				r.whole = false
				// Each line at this depth names one of vcenter's settings. One that does not read as a
				// name and a value could be the address written another way: it is not passed over.
				if !nestedLine.MatchString(line) {
					return "", false
				}
				name, rest, _ := strings.Cut(strings.TrimLeft(line, " "), ":")
				if strings.Trim(name, `"'`) == "address" && !r.take(rest) {
					return "", false
				}
			}
		default:
			return "", false
		}
	}
	if !done() || !seen {
		return "", false
	}
	if literal {
		// The empty lines after its last line are not part of it.
		for len(block) > 0 && block[len(block)-1] == "" {
			block = block[:len(block)-1]
		}
		r.value = strings.Join(block, "\n")
		if lineBreak && len(block) > 0 {
			r.value += "\n"
		}
	}
	return r.value, true
}
