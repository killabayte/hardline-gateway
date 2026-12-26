// Package privacy checks that a file or a directory that is open belongs to
// the current user alone, and locks a file between processes. It knows
// nothing of what is in them.
package privacy

import (
	"errors"
	"io/fs"
	"strings"
)

// What stands against an open file or directory. The problems that a
// function of this package returns are these, or begin with one of the other
// two that are written here. None holds a path.
const (
	NotRegular   = "is not a regular file"
	NotDirectory = "is not a directory"
	NotOwned     = "is not owned by the current user"
	HasList      = "has an access control list, which can open it to other users"

	open      = "is open to other users"
	unchecked = "cannot be checked"
)

// IsOpen reports whether the problem is that the mode opens the file to
// other users.
func IsOpen(problem string) bool { return strings.HasPrefix(problem, open) }

// Reason returns the cause of a file error without the path, which the
// caller states itself.
func Reason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
