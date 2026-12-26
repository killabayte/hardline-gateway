//go:build darwin || linux

package privacy

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// Supported: the checks and the lock work on this operating system.
const Supported = true

// Guarded are the flags to open a file with whose name may lead to
// something else by now: a symbolic link in its place is refused, and the
// open does not wait on something that is not a file.
const Guarded = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

// File says in what way the open file is not a private file of the user
// with the identity uid. It is empty for a regular file that the user owns,
// that has no permission for anyone else and that has no access control
// list.
func File(f *os.File, uid int) (problem string) {
	return exposure(f, uid, func(m os.FileMode) string {
		if !m.IsRegular() {
			return NotRegular
		}
		return ""
	})
}

// Directory is File for a directory.
func Directory(f *os.File, uid int) (problem string) {
	return exposure(f, uid, func(m os.FileMode) string {
		if !m.IsDir() {
			return NotDirectory
		}
		return ""
	})
}

func exposure(f *os.File, uid int, kind func(os.FileMode) string) string {
	info, err := f.Stat()
	if err != nil {
		return unchecked + " (" + Reason(err) + ")"
	}
	if problem := kind(info.Mode()); problem != "" {
		return problem
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != uid {
		return NotOwned
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Sprintf(open+" (mode %04o)", perm)
	}
	listed, err := hasACL(f)
	if err != nil {
		return unchecked + " for an access control list (" + Reason(err) + ")"
	}
	if listed {
		return HasList
	}
	return ""
}

// Names returns how many names the open file has in its volume. It is zero
// for a file that was removed.
func Names(f *os.File) (uint64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("the answer of the system has an unexpected form")
	}
	return uint64(st.Nlink), nil
}

// Lock takes a lock on the open file without waiting: one that shuts out
// every other, or one that several may have together. taken is false, and
// there is no error, where another holder stands against it. The system
// gives the lock back when the process ends in whatever way.
func Lock(f *os.File, exclusive bool) (taken bool, err error) {
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	for {
		switch err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); {
		case err == nil:
			return true, nil
		case errors.Is(err, syscall.EINTR):
		case errors.Is(err, syscall.EWOULDBLOCK):
			return false, nil
		default:
			return false, err
		}
	}
}

// Release gives the lock back and closes the file. To close it is not
// enough: a program that this process is starting at that moment has the
// file as well until it runs, and the lock with it.
func Release(f *os.File) {
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	f.Close()
}

// Writable reports whether the current user can change what is in the
// directory at path. An error means that this is not known.
func Writable(path string) (bool, error) {
	const write = 2 // W_OK of access(2)
	switch err := syscall.Access(path, write); {
	case err == nil:
		return true, nil
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EROFS):
		return false, nil
	default:
		return false, err
	}
}
