// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package doc

import "testing"

func TestParse(t *testing.T) {
	for text, want := range map[string]bool{
		`{"a": 1}`:    true,
		` [1, 2] `:    true,
		`"text"`:      true,
		`null`:        true,
		``:            false,
		`{"a": 1`:     false,
		`{"a": 1} {}`: false,
		`{"a": 1} x`:  false,
		`no JSON`:     false,
	} {
		if _, ok := Parse([]byte(text)); ok != want {
			t.Errorf("Parse(%q) ok = %v, want %v", text, ok, want)
		}
	}
}

func TestAt(t *testing.T) {
	value, ok := Parse([]byte(`{"items": [{"info": {"name": "one", "size": 5.0}}, "two"], "none": null}`))
	if !ok {
		t.Fatal("the test's JSON does not parse")
	}
	for _, c := range []struct {
		path []any
		want string
	}{
		{[]any{"items", 0, "info", "name"}, "one"},
		{[]any{"items", 0, "info", "size"}, "5.0"}, // a number as it is written
		{[]any{"items", 1}, "two"},
		{[]any{"items", 2}, ""},
		{[]any{"items", -1}, ""},
		{[]any{"items", "info"}, ""},
		{[]any{"items", 1, "info", "name"}, ""},
		{[]any{"none", "info"}, ""},
		{[]any{"absent", 0, "info"}, ""},
		{[]any{"items"}, ""}, // an array is not text
	} {
		if got := Text(At(value, c.path...)); got != c.want {
			t.Errorf("Text(At(%v)) = %q, want %q", c.path, got, c.want)
		}
	}
	if n := len(List(At(value, "items"))); n != 2 {
		t.Errorf("List(items) has %d items, want 2", n)
	}
	if n := len(List(At(value, "none"))); n != 0 {
		t.Errorf("List(none) has %d items, want 0", n)
	}
}
