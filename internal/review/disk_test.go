package review_test

import (
	"crypto/rand"
	"os"
	"time"

	"github.com/killabayte/hardline-gateway/internal/journal"
)

// quick is a disk that does not wait until anything lasts.
type quick struct{}

func (quick) Write(f *os.File, lines []byte) (int, error) { return f.Write(lines) }
func (quick) Sync(*os.File) error                         { return nil }
func (quick) Truncate(f *os.File, size int64) error       { return f.Truncate(size) }

// storeIn returns the journals in a directory, as one more process would
// have them.
func storeIn(dir string, disk journal.Disk) *journal.Store {
	return journal.NewOn(disk, func() (string, error) { return dir, nil }, rand.Reader, time.Now)
}
