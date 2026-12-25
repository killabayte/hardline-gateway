package main

import (
	"fmt"
	"os"
	"syscall"
	"testing"
	"unsafe"
)

// terminal opens a pseudo-terminal: the side that a terminal program holds,
// and the side that a command gets as its standard input. The caller closes
// both.
func terminal(t *testing.T) (holder, input *os.File) {
	t.Helper()
	holder, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal can be opened here: %v", err)
	}
	var unlocked, number uint32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, holder.Fd(), syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlocked))); errno != 0 {
		t.Fatalf("the pseudo-terminal cannot be unlocked: %v", errno)
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, holder.Fd(), syscall.TIOCGPTN, uintptr(unsafe.Pointer(&number))); errno != 0 {
		t.Fatalf("the pseudo-terminal has no name: %v", errno)
	}
	input, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("the pseudo-terminal cannot be opened here: %v", err)
	}
	return holder, input
}
