// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package console

import (
	"os"
	"syscall"
	"unsafe"
)

// openTerminal opens the terminal this process is run from, whatever its standard input is.
func openTerminal() (Terminal, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDONLY, 0)
	if err != nil {
		return nil, errNoTerminal
	}
	return file{f}, nil
}

func (f file) EchoOff() (func(), error) {
	var old syscall.Termios
	if err := ioctl(f.Fd(), getTermios, &old); err != nil {
		return nil, err
	}
	// As a shell's read -s: no echo, but the new line that ends the answer is the caller's to show.
	quiet := old
	quiet.Lflag &^= syscall.ECHO | syscall.ECHOE | syscall.ECHOK | syscall.ECHONL
	quiet.Lflag |= syscall.ICANON | syscall.ISIG
	if err := ioctl(f.Fd(), setTermios, &quiet); err != nil {
		return nil, err
	}
	return func() { _ = ioctl(f.Fd(), setTermios, &old) }, nil
}

func ioctl(fd uintptr, request uint, t *syscall.Termios) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(request), uintptr(unsafe.Pointer(t))); errno != 0 {
		return errno
	}
	return nil
}
