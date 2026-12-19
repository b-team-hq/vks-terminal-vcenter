// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package toolbox

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strconv"
)

// The toolbox contracts this server runs. A toolbox image says which contract it keeps in a line
// of its log, before the line that says it is ready (vks-terminal-toolbox's docs/contract.md). An
// image from before the contract had a number prints no such line, and counts as contract 0.
const (
	OldestContract = 0
	NewestContract = 1
)

// logTail is how many of the last lines of a pod's log the server reads to see whether the
// toolbox is ready.
const logTail = 50

// contractLine is the line of a log that names the contract. A pod's log mixes standard error in,
// so the line need not be the first.
var contractLine = regexp.MustCompile(`(?m)^vks-terminal: contract ([1-9][0-9]{0,8})\r?$`)

// contractOf is the toolbox contract a log names: the number of its first contract line, or 0 if
// it has none.
func contractOf(log []byte) int {
	m := contractLine.FindSubmatch(log)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(string(m[1]))
	return n
}

// contractMismatch says why a server of version, which runs toolboxes of the contracts oldest to
// newest, cannot run a toolbox of contract, or "" if it can.
func contractMismatch(contract, oldest, newest int, version string) string {
	if contract >= oldest && contract <= newest {
		return ""
	}
	if version == "" {
		version = "dev"
	}
	if contract > newest {
		upTo := "contract " + strconv.Itoa(newest)
		if newest > 1 {
			upTo = "contracts up to " + strconv.Itoa(newest)
		}
		return fmt.Sprintf("the toolbox image keeps toolbox contract %d, which is newer than this version of "+
			"VKS Terminal for vCenter (%s) knows: it runs toolboxes of %s. Ask whoever manages VKS Terminal for "+
			"vCenter to upgrade it, or to use a toolbox image made for this version.", contract, version, upTo)
	}
	image := "keeps toolbox contract " + strconv.Itoa(contract)
	if contract == 0 {
		image = "is from before toolbox contracts"
	}
	runs := "contract " + strconv.Itoa(oldest)
	if newest > oldest {
		runs = fmt.Sprintf("contracts %d to %d", oldest, newest)
	}
	return fmt.Sprintf("the toolbox image %s, which is too old for this version of VKS Terminal for vCenter (%s): "+
		"it runs toolboxes of %s. Ask whoever manages VKS Terminal for vCenter to use a toolbox image made for "+
		"this version.", image, version, runs)
}

// contract is the toolbox contract the log of pod name names. tail is the end of that log, which
// the caller has read already. A short log is all there in tail. Of a longer one tail may have
// lost the contract line, which is among the first, so then the whole log is read.
func (m *Manager) contract(ctx context.Context, name string, tail []byte) (int, error) {
	if n := contractOf(tail); n != 0 || bytes.Count(tail, []byte("\n")) < logTail {
		return n, nil
	}
	whole, err := m.Kube.Raw(ctx, "GET", m.path(name)+"/log?container="+Container, nil)
	if err != nil {
		return 0, err
	}
	return contractOf(whole), nil
}
