package journal

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/killabayte/hardline-gateway/internal/privacy"
)

// The failures of a journal. Their texts are written here and hold nothing
// that anybody sent.
var (
	// ErrBusy: another holder has the journal of the change: a submission,
	// a reconciliation, or whoever reads the history at this moment.
	ErrBusy = errors.New("it is in use by another Hardline process or call")
	// ErrFull: there is no room for everything that the submission may
	// have to record.
	ErrFull = errors.New("it has no room for another submission")
	// ErrDamaged: the file does not say what Hardline writes.
	ErrDamaged = errors.New("it is damaged")
	// ErrUnusable: the file or its directory could not be used, or not
	// safely.
	ErrUnusable = errors.New("it cannot be used")
)

// Problem is a failure with what the owner needs to look into it.
type Problem struct {
	// Name is that of the file, and empty where it is the directory.
	Name string
	Kind error
	// Detail is a text of this program or of the operating system.
	Detail string
}

func (p *Problem) Error() string {
	text := "the directory of the journals"
	if p.Name != "" {
		text = "the journal " + p.Name
	}
	text += ": " + p.Kind.Error()
	if p.Detail != "" {
		text += ": " + p.Detail
	}
	return text
}

func (p *Problem) Unwrap() error { return p.Kind }

const (
	// limit is how large the journal of one change is at most, in bytes.
	limit = 16 << 20
	// largeRecord bounds the first record of a submission, which has the
	// texts, and smallRecord every other one.
	largeRecord = 1 << 20
	smallRecord = 4 << 10
)

// Disk does what changes a journal. Every operation of it may fail, and a
// failed one may have been done all the same.
type Disk interface {
	Write(f *os.File, lines []byte) (int, error)
	Sync(f *os.File) error
	Truncate(f *os.File, size int64) error
}

type disk struct{}

func (disk) Write(f *os.File, lines []byte) (int, error) { return f.Write(lines) }
func (disk) Sync(f *os.File) error                       { return f.Sync() }
func (disk) Truncate(f *os.File, size int64) error       { return f.Truncate(size) }

// Store is the directory of the journals of one user.
type Store struct {
	where  func() (string, error)
	random io.Reader
	now    func() time.Time
	disk   Disk

	mu sync.Mutex
	// lasting is the directory whose own name was synchronized, with
	// everything above it.
	lasting os.FileInfo
}

// DefaultDir returns the place of the journals: hardline/journal in the
// user's configuration directory. The place of a configuration file has no
// part in it, so two configurations of one user share the journals.
func DefaultDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "hardline", "journal"), nil
}

// New returns the store in a directory, which is looked up and created when
// it is needed. The identifiers of submissions are made from random.
func New(where func() (string, error), random io.Reader, now func() time.Time) *Store {
	return NewOn(disk{}, where, random, now)
}

// NewOn is New with something in the place of the disk, for tests.
func NewOn(d Disk, where func() (string, error), random io.Reader, now func() time.Time) *Store {
	return &Store{where: where, random: random, now: now, disk: d}
}

// uid is a variable so that a test can stand in for another user, and
// writable so that it can fail.
var (
	uid      = os.Getuid
	writable = privacy.Writable
)

// place is the open directory of the journals.
type place struct {
	path string
	root *os.Root
	dir  *os.File
}

func (p *place) close() {
	if p.dir != nil {
		p.dir.Close()
	}
	p.root.Close()
}

// open opens the directory of the journals after checking, on what was
// actually opened, that it is private. Without create it returns nil where
// there is none.
func (s *Store) open(create bool) (*place, error) {
	refuse := func(detail string) (*place, error) { return nil, &Problem{Kind: ErrUnusable, Detail: detail} }
	path, err := s.where()
	switch {
	case !privacy.Supported:
		return refuse("this operating system is not supported")
	case err != nil:
		return refuse("the configuration directory of the user was not found")
	case !filepath.IsAbs(path):
		return refuse("the configuration directory of the user is not an absolute path")
	}
	if create {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return refuse("it cannot be created (" + privacy.Reason(err) + ")")
		}
		// What the umask takes away is not given back: by now the name may
		// lead to something else.
		if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return refuse("it cannot be created (" + privacy.Reason(err) + ")")
		}
	}
	named, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && !create:
		return nil, nil
	case err != nil:
		return refuse("it cannot be checked (" + privacy.Reason(err) + ")")
	case !named.IsDir():
		return refuse("its path leads to something that is not a directory itself")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return refuse("it cannot be opened (" + privacy.Reason(err) + ")")
	}
	p := &place{path: path, root: root}
	if p.dir, err = root.Open("."); err != nil {
		p.close()
		return refuse("it cannot be opened (" + privacy.Reason(err) + ")")
	}
	if opened, err := p.dir.Stat(); err != nil || !os.SameFile(named, opened) {
		p.close()
		return refuse("it is not the one that its path named a moment ago")
	}
	if problem := privacy.Directory(p.dir, uid()); problem != "" {
		p.close()
		return refuse("it " + problem)
	}
	return p, nil
}

// file opens one journal, checks that it is a private file with one name,
// takes its lock without waiting, and reads all of it. A missing one is
// created where create is set.
func (p *place) file(name string, exclusive, create bool) (f *os.File, h *History, size int64, torn bool, err error) {
	refuse := func(kind error, detail string) (*os.File, *History, int64, bool, error) {
		if f != nil {
			privacy.Release(f)
		}
		return nil, nil, 0, false, &Problem{Name: name, Kind: kind, Detail: detail}
	}
	flags := os.O_RDONLY
	if exclusive {
		flags = os.O_RDWR | os.O_APPEND
	}
	if create {
		f, err = p.root.OpenFile(name, flags|os.O_CREATE|os.O_EXCL|privacy.Guarded, 0o600)
		if err == nil {
			err = f.Chmod(0o600)
		} else if errors.Is(err, fs.ErrExist) {
			f, err = nil, nil
		}
		if err != nil {
			return refuse(ErrUnusable, "it cannot be created ("+privacy.Reason(err)+")")
		}
	}
	if f == nil {
		if f, err = p.root.OpenFile(name, flags|privacy.Guarded, 0); err != nil {
			f = nil
			return refuse(ErrUnusable, "it cannot be opened ("+privacy.Reason(err)+")")
		}
	}
	if problem := privacy.File(f, uid()); problem != "" {
		return refuse(ErrUnusable, "it "+problem)
	}
	taken, err := privacy.Lock(f, exclusive)
	switch {
	case err != nil:
		return refuse(ErrUnusable, "it cannot be locked ("+privacy.Reason(err)+")")
	case !taken:
		return refuse(ErrBusy, "")
	}
	// What was locked has to be what the name leads to, and to have no other
	// name. Nobody else can change that by now but the user.
	opened, err := f.Stat()
	if err != nil {
		return refuse(ErrUnusable, "it cannot be checked ("+privacy.Reason(err)+")")
	}
	if named, err := p.root.Lstat(name); err != nil || !os.SameFile(named, opened) {
		return refuse(ErrUnusable, "its name leads to something else")
	}
	if names, err := privacy.Names(f); err != nil || names != 1 {
		return refuse(ErrUnusable, "it has another name as well")
	}

	data, err := io.ReadAll(io.NewSectionReader(f, 0, limit+1))
	switch {
	case err != nil:
		return refuse(ErrUnusable, "it cannot be read ("+privacy.Reason(err)+")")
	case len(data) > limit:
		return refuse(ErrDamaged, "it is larger than Hardline makes one")
	}
	// What follows the last line feed was not written to its end, so nobody
	// went on by it.
	size = int64(bytes.LastIndexByte(data, '\n') + 1)
	torn = size < int64(len(data))
	h = newHistory(name)
	for line := range bytes.Lines(data[:size]) {
		r, err := decode(line[:len(line)-1])
		if err == nil {
			err = h.apply(r)
		}
		if err != nil {
			return refuse(ErrDamaged, fmt.Sprintf("line %d: %v", h.records+1, err))
		}
	}
	return f, h, size, torn, nil
}

var fileName = regexp.MustCompile(`^[0-9a-f]{64}\.jsonl$`)

// Names returns the names of the journals, and those of everything else in
// their directory that is not hidden. Where there is no directory there is
// no journal.
func (s *Store) Names() (journals, others []string, err error) {
	p, err := s.open(false)
	if err != nil || p == nil {
		return nil, nil, err
	}
	defer p.close()
	entries, err := fs.ReadDir(p.root.FS(), ".")
	if err != nil {
		return nil, nil, &Problem{Kind: ErrUnusable, Detail: "it cannot be read (" + privacy.Reason(err) + ")"}
	}
	for _, entry := range entries {
		switch name := entry.Name(); {
		case fileName.MatchString(name):
			journals = append(journals, name)
		case name[0] != '.':
			others = append(others, name)
		}
	}
	return journals, others, nil
}

// Read returns what the journal with the name says, and changes nothing. It
// has the journal for that moment: whoever submits then finds it in use.
func (s *Store) Read(name string) (*History, error) {
	p, err := s.open(false)
	if err != nil {
		return nil, err
	}
	if p == nil || !fileName.MatchString(name) {
		return nil, &Problem{Name: name, Kind: ErrUnusable, Detail: "there is no such journal"}
	}
	defer p.close()
	f, h, _, _, err := p.file(name, false, false)
	if err != nil {
		return nil, err
	}
	privacy.Release(f)
	return h, nil
}

// Open takes the journal of a change for the caller alone, until Close. It
// does not wait for another holder. The journal is created where there is
// none.
func (s *Store) Open(key Key) (*Change, error) { return s.take(key.file(), true) }

// OpenFile is Open for a journal that is there, by its name.
func (s *Store) OpenFile(name string) (*Change, error) {
	if !fileName.MatchString(name) {
		return nil, &Problem{Name: name, Kind: ErrUnusable, Detail: "there is no such journal"}
	}
	return s.take(name, false)
}

func (s *Store) take(name string, create bool) (*Change, error) {
	p, err := s.open(create)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, &Problem{Name: name, Kind: ErrUnusable, Detail: "there is no such journal"}
	}
	f, h, size, torn, err := p.file(name, true, create)
	if err != nil {
		p.close()
		return nil, err
	}
	return &Change{store: s, place: p, f: f, name: name, history: h, size: size, torn: torn, own: -1}, nil
}

// last makes the names of the directory and of everything above it last,
// where this process has not done so for this directory. Another one may
// have created it and ended before it could.
func (s *Store) last(p *place) error {
	info, err := p.dir.Stat()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lasting != nil && os.SameFile(s.lasting, info) {
		return nil
	}
	for path := filepath.Dir(p.path); ; path = filepath.Dir(path) {
		// Nobody has made a name in a directory that the user cannot change.
		// Where that is not known, nothing says that the names last.
		if can, err := writable(path); err != nil {
			return err
		} else if !can {
			break
		}
		above, err := os.Open(path)
		if err != nil {
			return err
		}
		err = s.disk.Sync(above)
		above.Close()
		if err != nil {
			return err
		}
		if path == filepath.Dir(path) {
			break
		}
	}
	s.lasting = info
	return nil
}

// Change is the journal of one change while its holder has it alone.
type Change struct {
	store   *Store
	place   *place
	f       *os.File
	name    string
	history *History
	// size is where the whole records end, and torn that something follows.
	size int64
	torn bool
	// ready: what was read lasts, so that something can be added to it.
	// broken: an operation failed, and nobody knows what the file has.
	ready, broken bool
	// own is the submission of this holder, negative for none, and before
	// what it was when an operation failed.
	own    int
	before *Submission
}

// Close gives the journal back.
func (c *Change) Close() {
	privacy.Release(c.f)
	c.place.close()
}

// History returns what the journal says. It is not to be relied on after an
// operation of the change failed.
func (c *Change) History() *History { return c.history }

// Submission returns the submission of this holder as far as it is known to
// be recorded. After an operation failed it is what was known before that,
// and it says that the journal failed.
func (c *Change) Submission() Submission {
	switch {
	case c.before != nil:
		s := c.before.Clone()
		s.Stop = StopJournal
		return s
	case c.own < 0:
		return Submission{}
	default:
		return c.history.submissions[c.own].Clone()
	}
}

func (c *Change) problem(kind error, detail string) error {
	return &Problem{Name: c.name, Kind: kind, Detail: detail}
}

// add writes records at the end of the journal, in one piece, and returns
// once they last. It leaves room for that many small records after them.
//
// A failure says nothing of what the file has by then: the records may be
// there. So nothing is added after one, and whoever opens the journal next
// reads what is there.
func (c *Change) add(room int, records ...record) error {
	if c.broken {
		return c.problem(ErrUnusable, "an operation on it failed before")
	}
	at := c.store.now().UTC().Format(moment)
	var lines []byte
	for i := range records {
		r := &records[i]
		r.Version, r.Seq, r.At = version, c.history.records+1+i, at
		line, err := encode(*r)
		bound := smallRecord
		if r.Kind == kindSubmission {
			bound = largeRecord
		}
		if err != nil || len(line) > bound {
			return c.problem(ErrUnusable, "a record cannot be written")
		}
		lines = append(lines, line...)
	}
	if c.size+int64(len(lines))+int64(room)*smallRecord > limit {
		return c.problem(ErrFull, "")
	}

	var before *Submission
	if c.own >= 0 {
		s := c.Submission()
		before = &s
	}
	fail := func(detail string) error {
		c.broken, c.before = true, before
		return c.problem(ErrUnusable, detail)
	}
	for _, r := range records {
		if err := c.history.apply(r); err != nil {
			return fail("a record does not belong there: " + err.Error())
		}
	}
	if !c.ready {
		if err := c.settle(); err != nil {
			return fail("it could not be made to last (" + privacy.Reason(err) + ")")
		}
		c.ready = true
	}
	if n, err := c.store.disk.Write(c.f, lines); err != nil {
		return fail("it could not be written (" + privacy.Reason(err) + ")")
	} else if n != len(lines) {
		return fail("it could not be written to the end")
	}
	if err := c.store.disk.Sync(c.f); err != nil {
		return fail("it could not be made to last (" + privacy.Reason(err) + ")")
	}
	c.size += int64(len(lines))
	return nil
}

// settle takes away what an earlier process did not write to its end, and
// makes everything last that was read: the records, the name of the file
// and the directory.
func (c *Change) settle() error {
	if c.torn {
		if err := c.store.disk.Truncate(c.f, c.size); err != nil {
			return err
		}
	}
	if info, err := c.f.Stat(); err != nil {
		return err
	} else if info.Size() != c.size {
		return errors.New("its size is another one")
	}
	if err := c.store.disk.Sync(c.f); err != nil {
		return err
	}
	if err := c.store.disk.Sync(c.place.dir); err != nil {
		return err
	}
	return c.store.last(c.place)
}

// begin makes the first record of a submission.
func (c *Change) begin(h Header) (record, error) {
	var bits [16]byte
	if _, err := io.ReadFull(c.store.random, bits[:]); err != nil {
		return record{}, c.problem(ErrUnusable, "no new identifier could be made")
	}
	id := idKind + hex.EncodeToString(bits[:])
	if _, taken := c.history.ids[id]; taken || c.own >= 0 {
		return record{}, c.problem(ErrUnusable, "no new submission can begin")
	}
	return record{Submission: id, Kind: kindSubmission, Header: written(h)}, nil
}

// Simulate records a submission in dry-run: that it was made, and that it is
// over.
func (c *Change) Simulate(h Header) error {
	first, err := c.begin(h)
	if err != nil {
		return err
	}
	return c.start(0, first, record{Submission: first.Submission, Kind: kindEnd, Stop: StopSimulated})
}

// Begin records a submission together with the intent of its first step.
// Once it has returned without an error that step may be sent, once. There
// is room by then for everything that the submission can have to record,
// and for a finding of the owner.
func (c *Change) Begin(h Header) error {
	first, err := c.begin(h)
	if err != nil {
		return err
	}
	// The outcomes, the other intents, the end and a finding.
	room := 2*len(h.Plan.Steps) + 1
	return c.start(room, first, record{Submission: first.Submission, Kind: kindIntent, Step: 1})
}

func (c *Change) start(room int, records ...record) error {
	next := len(c.history.submissions)
	if err := c.add(room, records...); err != nil {
		return err
	}
	c.own = next
	return nil
}

// Intent records that the next step is about to be sent. Once it has
// returned without an error that step may be sent, once.
func (c *Change) Intent() error {
	s := c.Submission()
	return c.add(0, record{Submission: s.ID, Kind: kindIntent, Step: s.intents + 1})
}

// Outcome records what is known of the step with the last intent.
func (c *Change) Outcome(step Step) error {
	s := c.Submission()
	return c.add(0, record{Submission: s.ID, Kind: kindOutcome, Step: s.intents, Outcome: step.Outcome, RemoteID: step.RemoteID, Reason: step.Reason})
}

// End records that the submission is over.
func (c *Change) End(stop Stop, v Verification) error {
	return c.add(0, record{Submission: c.Submission().ID, Kind: kindEnd, Stop: stop, Verification: &v})
}

// Reconcile records what the owner established of a step of any submission
// of the change.
func (c *Change) Reconcile(id string, step int, finding Finding) error {
	return c.add(0, record{Submission: id, Kind: kindReconciled, Step: step, Finding: finding})
}
