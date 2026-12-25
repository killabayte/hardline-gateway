//go:build darwin || linux

package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
)

const supported = true

var errUnsupported error

// maxSize bounds the configuration file.
const maxSize = 1 << 20

// currentUID is a variable so that a test can stand in for another user.
var currentUID = os.Getuid

// readPrivate returns the content of the configuration file after checking,
// on the file that was actually opened, that it is a regular file, owned by
// the current user, closed to everyone else and of a sane size.
func readPrivate(path string) ([]byte, error) {
	refuse := func(problem, fix string, cause error) ([]byte, error) {
		return nil, &LoadError{Path: path, Problem: problem, Fix: fix, cause: cause}
	}

	// O_NOFOLLOW refuses a symbolic link in place of the file. O_NONBLOCK
	// keeps the open from waiting on something that is not a file.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return refuse("does not exist", "Create it with: hardline init", err)
	case errors.Is(err, syscall.ELOOP):
		return refuse("is a symbolic link", "Put the configuration file itself at this path.", err)
	case err != nil:
		return refuse("cannot be opened ("+reason(err)+")", "", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return refuse("cannot be checked ("+reason(err)+")", "", err)
	}
	if !info.Mode().IsRegular() {
		return refuse("is not a regular file", "", nil)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != currentUID() {
		return refuse("is not owned by the current user", "Hardline reads only a configuration that its own user owns.", nil)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return refuse(fmt.Sprintf("is open to other users (mode %04o)", perm),
			"Check its content, then make it private: chmod 600", nil)
	}
	if info.Size() > maxSize {
		return refuse("is larger than 1 MiB", "", nil)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return refuse("cannot be read ("+reason(err)+")", "", err)
	}
	if len(data) > maxSize {
		return refuse("is larger than 1 MiB", "", nil)
	}
	return data, nil
}

// reason returns the cause of a file error without the path, which the
// caller states itself.
func reason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
