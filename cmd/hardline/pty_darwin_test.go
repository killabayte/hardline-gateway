package main

import (
	"bytes"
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
	name := make([]byte, 128)
	for _, call := range []struct {
		request uintptr
		arg     uintptr
	}{
		{syscall.TIOCPTYGRANT, 0},
		{syscall.TIOCPTYUNLK, 0},
		{syscall.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))},
	} {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, holder.Fd(), call.request, call.arg); errno != 0 {
			t.Fatalf("the pseudo-terminal cannot be set up: %v", errno)
		}
	}
	input, err = os.OpenFile(string(name[:bytes.IndexByte(name, 0)]), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	return holder, input
}
