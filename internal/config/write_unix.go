//go:build darwin || linux

package config

import (
	"fmt"
	"os"
)

// writeTemp writes data to a new private file in dir and returns its name.
//
// The file is checked before a byte of the policy goes into it: it has to be
// readable and writable by its owner and by nobody else, whatever the umask
// is and whatever the directory passes on to its files.
func writeTemp(dir string, data []byte) (string, error) {
	f, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return "", fmt.Errorf("cannot write in the configuration directory: %w", err)
	}
	name := f.Name()
	err = makePrivate(f, dir)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

// setMode is a variable so that a test can see what happens when the mode
// does not take.
var setMode = func(f *os.File) error { return f.Chmod(0o600) }

// makePrivate gives the new file the mode 0600 and checks that this made it
// a private file of the current user.
func makePrivate(f *os.File, dir string) error {
	if err := setMode(f); err != nil {
		return fmt.Errorf("cannot make a new file in %s private: %w", dir, err)
	}
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("cannot check a new file in %s: %w", dir, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		return fmt.Errorf("nothing was written, because a new file in %s has the mode %04o instead of 0600", dir, perm)
	}
	if problem, _ := exposure(f); problem != "" {
		return fmt.Errorf("nothing was written, because a new file in %s %s. The directory may pass this on to its files: correct the directory or choose another one", dir, problem)
	}
	return nil
}
