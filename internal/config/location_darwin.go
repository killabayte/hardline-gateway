package config

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unsafe"
)

// A volume of macOS usually takes "CONFIG.JSON" and "config.json" for one
// name. The location has to be one text for one file, so it is spelled the
// way the volume itself spells it.

// realDirectory returns the name that the system has for the directory:
// absolute, without a symbolic link, and in the stored spelling of every
// part. It asks for the path of the open directory with fcntl(2).
func realDirectory(dir string) (string, error) {
	d, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	defer d.Close()
	if info, err := d.Stat(); err != nil || !info.IsDir() {
		return "", errors.New("not a directory")
	}
	conn, err := d.SyscallConn()
	if err != nil {
		return "", err
	}
	buf := make([]byte, 1024) // MAXPATHLEN, which F_GETPATH asks for
	var errno syscall.Errno
	err = conn.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETPATH, uintptr(unsafe.Pointer(&buf[0])))
	})
	if err != nil {
		return "", err
	}
	if errno != 0 {
		return "", errno
	}
	end := bytes.IndexByte(buf, 0)
	if end <= 0 || buf[0] != '/' {
		return "", errors.New("the system gave no path for the directory")
	}
	return string(buf[:end]), nil
}

// realName returns the name of the file as its directory stores it. A file
// that is not there yet gets the name it is asked for by.
func realName(dir, base string) (string, error) {
	file, err := os.Lstat(filepath.Join(dir, base))
	if err != nil {
		return base, nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return "", errors.New("cannot read the directory of the configuration")
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return "", errors.New("cannot read the directory of the configuration")
	}
	if slices.Contains(names, base) {
		return base, nil
	}
	// The file is there under another spelling of this name. A second name
	// of the same file, a hard link, is not such a spelling.
	var same, spelled []string
	for _, name := range names {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !os.SameFile(info, file) {
			continue
		}
		same = append(same, name)
		if strings.EqualFold(name, base) {
			spelled = append(spelled, name)
		}
	}
	switch {
	case len(spelled) == 1:
		return spelled[0], nil
	case len(spelled) == 0 && len(same) == 1:
		return same[0], nil
	}
	return "", errors.New("cannot tell which name the configuration file has in its directory")
}
