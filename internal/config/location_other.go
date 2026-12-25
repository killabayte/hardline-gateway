//go:build !darwin

package config

import (
	"errors"
	"os"
	"path/filepath"
)

// realDirectory returns the directory as an absolute path without a symbolic
// link.
func realDirectory(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		wd, err := os.Getwd()
		if err != nil {
			return "", errors.New("cannot find the current directory")
		}
		// Joined as text: the filesystem has to resolve the path, since
		// cleaning it first would take "link/.." away.
		dir = wd + string(filepath.Separator) + dir
	}
	return filepath.EvalSymlinks(dir)
}

// realName returns the name of the file as its directory stores it, which
// here is the name as it is written: two spellings are two files.
func realName(_, base string) (string, error) { return base, nil }
