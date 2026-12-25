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

// currentUID is a variable so that a test can stand in for another user.
var currentUID = os.Getuid

// readPrivate returns the content of the configuration file after checking,
// on the file that was actually opened, that it is private and of a sane
// size.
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

	if problem, fix := exposure(f); problem != "" {
		return refuse(problem, fix, nil)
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

// exposure says in what way the open file is not a private file of the
// current user, and what to do about it. The problem is empty for a regular
// file that the current user owns, that has no permission for anyone else
// and that has no access control list.
func exposure(f *os.File) (problem, fix string) {
	info, err := f.Stat()
	if err != nil {
		return "cannot be checked (" + reason(err) + ")", ""
	}
	if !info.Mode().IsRegular() {
		return "is not a regular file", ""
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != currentUID() {
		return "is not owned by the current user", "Hardline reads only a configuration that its own user owns."
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Sprintf("is open to other users (mode %04o)", perm), "Check its content, then make it private: chmod 600"
	}
	listed, err := hasACL(f)
	if err != nil {
		return "cannot be checked for an access control list (" + reason(err) + ")", ""
	}
	if listed {
		return "has an access control list, which can open it to other users", "Look at the list with ls -le, then remove it: chmod -N"
	}
	return "", ""
}

// lockDir takes an exclusive lock on the directory of the configuration and
// returns the function that gives it back. It waits while another Hardline
// process holds the lock. The directory stays the same object when the file
// in it is replaced, which a lock on the file itself would not survive.
func lockDir(dir string) (unlock func(), err error) {
	d, err := os.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot lock the configuration directory: %w", err)
	}
	for {
		err = syscall.Flock(int(d.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		d.Close()
		return nil, fmt.Errorf("cannot lock the configuration directory %s: %w", dir, err)
	}
	return func() { d.Close() }, nil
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
