package privacy

import "os"

// hasACL always reports false on Linux, because the mode already tells.
// With a POSIX access control list the group bits of the mode hold the mask
// of the list, which bounds every named user and group, and the other bits
// hold its entry for everyone else. A file without any group or other bit
// therefore grants nothing through its list, and the mode check refuses the
// rest.
func hasACL(*os.File) (bool, error) { return false, nil }
