// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"os"
	"syscall"
)

// ENABLE_ECHO_INPUT: the console shows what is typed.
const enableEchoInput = 0x0004

var setConsoleMode = syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")

// openTerminal opens the console this process is run from, whatever its standard input is.
func openTerminal() (Terminal, error) {
	f, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		return nil, errNoTerminal
	}
	return file{f}, nil
}

func (f file) EchoOff() (func(), error) {
	h := syscall.Handle(f.Fd())
	var old uint32
	if err := syscall.GetConsoleMode(h, &old); err != nil {
		return nil, err
	}
	if err := setMode(h, old&^enableEchoInput); err != nil {
		return nil, err
	}
	return func() { _ = setMode(h, old) }, nil
}

func setMode(h syscall.Handle, mode uint32) error {
	if r, _, err := setConsoleMode.Call(uintptr(h), uintptr(mode)); r == 0 {
		return err
	}
	return nil
}
