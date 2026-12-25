//go:build !(darwin || linux)

package config

import "errors"

const supported = false

var errUnsupported = errors.New("this operating system is not supported: Hardline runs on macOS and Linux, where it can check that the configuration is private")

func readPrivate(path string) ([]byte, error) {
	return nil, &LoadError{
		Path:    path,
		Problem: "cannot be checked for privacy on this operating system",
		Fix:     "Hardline runs on macOS and Linux.",
	}
}

func writeTemp(string, []byte) (string, error) { return "", errUnsupported }

func lockDir(string) (func(), error) { return nil, errUnsupported }
