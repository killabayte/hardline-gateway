package privacy

import (
	"encoding/binary"
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// On macOS an access control list can give another user access to a file
// whose mode is 0600, and a directory can pass such a list on to every file
// created in it. The mode does not show it, so the list is read from the open
// file with fgetattrlist(2).

// attrList is struct attrlist of getattrlist(2).
type attrList struct {
	bitmapCount uint16
	_           uint16
	common      uint32
	volume      uint32
	directory   uint32
	file        uint32
	fork        uint32
}

const (
	attrBitMapCount         = 5          // ATTR_BIT_MAP_COUNT
	attrCmnExtendedSecurity = 0x00400000 // ATTR_CMN_EXTENDED_SECURITY
	filesecNoACL            = 0xffffffff // KAUTH_FILESEC_NOACL

	// In struct kauth_filesec the number of entries follows the magic
	// number (4 bytes) and the owner and group identifiers (16 bytes each).
	filesecEntryCount = 36
)

// hasACL reports whether the open file has an access control list with at
// least one entry. Any entry counts, whatever it grants or denies: a
// configuration has no use for one.
func hasACL(f *os.File) (bool, error) {
	conn, err := f.SyscallConn()
	if err != nil {
		return false, err
	}
	list := attrList{bitmapCount: attrBitMapCount, common: attrCmnExtendedSecurity}
	buf := make([]byte, 8<<10)
	var errno syscall.Errno
	err = conn.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall6(syscall.SYS_FGETATTRLIST, fd,
			uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0)
	})
	if err != nil {
		return false, err
	}
	if errno != 0 {
		return false, errno
	}

	// The answer is its own length, then a reference to the security
	// information: an offset counted from the reference, and a length.
	const reference = 4
	if binary.NativeEndian.Uint32(buf) < reference+8 {
		return false, errors.New("the answer of the system is too short")
	}
	offset := int32(binary.NativeEndian.Uint32(buf[reference:]))
	length := binary.NativeEndian.Uint32(buf[reference+4:])
	if length == 0 {
		return false, nil // no security information: no list
	}
	start := reference + int(offset)
	if offset < 0 || length < filesecEntryCount+4 || start+filesecEntryCount+4 > len(buf) {
		return false, errors.New("the answer of the system has an unexpected form")
	}
	count := binary.NativeEndian.Uint32(buf[start+filesecEntryCount:])
	return count != 0 && count != filesecNoACL, nil
}
