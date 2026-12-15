// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package doc reads the JSON that vCenter and a Supervisor answer with, taking what is there and
// nothing for what is not: an answer of another shape reads as empty, which the installers check
// for, and never stops them halfway.
package doc

import (
	"bytes"
	"encoding/json"
	"io"
)

// Parse is the one JSON value in text; ok is false if text is not that.
func Parse(text []byte) (value any, ok bool) {
	d := json.NewDecoder(bytes.NewReader(text))
	d.UseNumber()
	if d.Decode(&value) != nil {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, false
	}
	return value, true
}

// At is the value at path in v: each step is the name of a member of an object, or the index of an
// item of an array. It is nil where there is none.
func At(v any, path ...any) any {
	for _, step := range path {
		switch step := step.(type) {
		case string:
			object, _ := v.(map[string]any)
			v = object[step]
		case int:
			array, _ := v.([]any)
			if step < 0 || step >= len(array) {
				return nil
			}
			v = array[step]
		}
	}
	return v
}

// Text is v if it is a string, a number as it is written, and nothing for anything else.
func Text(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	}
	return ""
}

// List is v's items if it is an array, and none otherwise.
func List(v any) []any {
	array, _ := v.([]any)
	return array
}
