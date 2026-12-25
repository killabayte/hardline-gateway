//go:build !darwin

package credential

import (
	"errors"
	"testing"
)

func TestKeychainNeedsMacOS(t *testing.T) {
	vault, err := Keychain("/home/someone/.config/hardline/config.json")
	if !errors.Is(err, ErrUnsupported) || vault != nil {
		t.Errorf("Keychain = %v, %v; want ErrUnsupported", vault, err)
	}
}
