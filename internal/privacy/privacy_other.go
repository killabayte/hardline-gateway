//go:build !(darwin || linux)

package privacy

import (
	"errors"
	"os"
)

// Supported: the checks and the lock work on this operating system.
const Supported = false

// Guarded are no flags here.
const Guarded = 0

var errUnsupported = errors.New("this operating system is not supported")

func File(*os.File, int) string      { return unchecked + " on this operating system" }
func Directory(*os.File, int) string { return unchecked + " on this operating system" }

func Names(*os.File) (uint64, error)    { return 0, errUnsupported }
func Lock(*os.File, bool) (bool, error) { return false, errUnsupported }
func Writable(string) (bool, error)     { return false, errUnsupported }

// Release closes the file.
func Release(f *os.File) { f.Close() }
