//go:build !darwin

package credential

// Keychain returns ErrUnsupported: the Keychain is a part of macOS.
func Keychain(location string) (Vault, error) { return nil, ErrUnsupported }
