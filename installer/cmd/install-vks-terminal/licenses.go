// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"embed"
	"fmt"
	"io"
	"io/fs"
	"path"
)

// The licences of what is in this program: this project's, and Go's, whose standard library and
// runtime are in it. The build adds them here (the Makefile); the repository has only a
// placeholder, which is all that a build without the Makefile has.
//
//go:embed licenses
var licenses embed.FS

const placeholder = "placeholder.txt"

// printLicenses writes every licence, each under its file's name.
func printLicenses(out io.Writer) error {
	found := false
	err := fs.WalkDir(licenses, "licenses", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || path.Base(name) == placeholder {
			return err
		}
		text, err := licenses.ReadFile(name)
		if err != nil {
			return err
		}
		found = true
		_, err = fmt.Fprintf(out, "==> %s\n\n%s\n", name, text)
		return err
	})
	if err == nil && !found {
		return fmt.Errorf("this build has no licences in it: see LICENSE and NOTICE in the source it was built from, and Go's own")
	}
	return err
}
