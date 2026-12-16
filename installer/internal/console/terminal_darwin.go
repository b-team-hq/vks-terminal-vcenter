// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package console

import "syscall"

// The ioctl requests that read and set a terminal's settings.
const (
	getTermios = syscall.TIOCGETA
	setTermios = syscall.TIOCSETA
)
