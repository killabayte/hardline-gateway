package review_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
)

// The tests here run the submission in processes of their own. What arrives
// at the forge is kept in a file outside of them, line by line, so that it
// is there also when the process is gone.

const (
	childDir  = "HARDLINE_TEST_CHILD"      // the directory of the test: a child submits there
	childKill = "HARDLINE_TEST_CHILD_KILL" // after which event the child kills itself
	childHold = "HARDLINE_TEST_CHILD_HOLD" // the child waits before its first step

	arrivals = "arrivals"
)

// TestChild is what a child process runs. In the test run itself it does
// nothing.
func TestChild(t *testing.T) {
	dir := os.Getenv(childDir)
	if dir == "" {
		return
	}
	p := &place{world: worldOf(t, dir), dir: filepath.Join(dir, "journal")}
	p.disk = traced{tr: p.tr, lasts: true}
	p.outside = func(step forge.Step) {
		line, err := json.Marshal(step)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(filepath.Join(dir, arrivals), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.Write(append(line, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	die := func() {
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	}
	kill := os.Getenv(childKill)
	p.tr.after = func(n int, _ string) {
		if strconv.Itoa(n) == kill {
			die()
		}
	}
	if os.Getenv(childHold) != "" {
		p.tr.before = func(_ int, event string) {
			if strings.HasPrefix(event, "send") && len(p.sent) == 0 {
				fmt.Println("holds")
				bufio.NewReader(os.Stdin).ReadString('\n')
			}
		}
	}
	r, id := prepared(t, "live", everything)
	made, record, err := r.Submit(context.Background(), id, p.against(r))
	if kill == "handover" {
		die()
	}
	switch {
	case errors.Is(err, journal.ErrBusy):
		fmt.Println("busy")
	case err != nil:
		fmt.Println("failed:", err)
	case made.Replayed:
		fmt.Println("replayed", made.Result(), made.ID)
	default:
		record()
		fmt.Println("submitted", made.Result(), made.ID)
	}
}

// worldOf is the forge after everything that arrived there.
func worldOf(t *testing.T, dir string) *world {
	t.Helper()
	w := newWorld(&trace{})
	data, err := os.ReadFile(filepath.Join(dir, arrivals))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		var step forge.Step
		if err := json.Unmarshal([]byte(line), &step); err != nil {
			t.Fatal(err)
		}
		w.next++
		w.sent = append(w.sent, step)
		w.takes(strconv.Itoa(w.next), step)
	}
	return w
}

type child struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

func start(t *testing.T, dir string, env ...string) *child {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	c := &child{cmd: exec.CommandContext(ctx, os.Args[0], "-test.run=^TestChild$")}
	c.cmd.Env = append(os.Environ(), append(env, childDir+"="+dir)...)
	c.cmd.Stderr = os.Stderr
	var err error
	if c.in, err = c.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, err := c.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c.out = bufio.NewReader(out)
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return c
}

// says returns the next line of the child.
func (c *child) says() string {
	line, _ := c.out.ReadString('\n')
	return strings.TrimSpace(line)
}

// ends waits for the child, and returns the signal that ended it.
func (c *child) ends() syscall.Signal {
	io.Copy(io.Discard, c.out)
	c.cmd.Wait()
	if status, ok := c.cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return status.Signal()
	}
	return 0
}

// A process is killed, and another one goes on with what is there.
func TestAProcessThatIsKilled(t *testing.T) {
	p := newPlace(t)
	r, id := prepared(t, "live", everything)
	if _, err := p.submit(context.Background(), r, id); err != nil {
		t.Fatal(err)
	}
	// nth is the number of the event that comes a few after the nth one that
	// is called so.
	nth := func(event string, times, more int) string {
		for n, one := range p.tr.events {
			if one == event {
				if times--; times == 0 {
					return strconv.Itoa(n + 1 + more)
				}
			}
		}
		t.Fatalf("no %s", event)
		return ""
	}
	for name, tc := range map[string]struct {
		at       string
		arrived  int
		want     journal.Result
		verified bool
	}{
		"before the first record":                    {nth("inspect", 2, 0), 0, "", false},
		"with an intent that lasts, before the step": {nth("write submission intent", 1, 1), 0, journal.ResultUncertain, false},
		"when the forge took the step":               {nth("send comment", 1, 0), 1, journal.ResultUncertain, false},
		"when the forge took the approval":           {nth("send approve", 1, 0), 4, journal.ResultUncertain, false},
		"with every outcome, before the end":         {nth("write end", 1, -1), 4, journal.ResultPublished, false},
		"with the end, before anybody was told":      {"handover", 4, journal.ResultPublished, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if signal := start(t, dir, childKill+"="+tc.at).ends(); signal != syscall.SIGKILL {
				t.Fatalf("the child ended with %v", signal)
			}
			after := &place{world: worldOf(t, dir), dir: filepath.Join(dir, "journal")}
			if len(after.sent) != tc.arrived {
				t.Fatalf("%d steps arrived", len(after.sent))
			}
			h := after.history(t)
			if tc.want == "" {
				if len(h) != 0 {
					t.Errorf("the journal has %+v", h)
				}
			} else if len(h) != 1 || h[0].Result() != tc.want || (h[0].Verification != nil) != tc.verified {
				t.Errorf("the journal has %+v", h)
			} else {
				after.honest(t, name, h[0])
			}
			after.another(t, name, everything)
		})
	}
}

// Several processes submit the same plan. While one has the change the
// others are told so, and after it they get what it did. Every step arrives
// once.
func TestProcessesThatSubmitTheSame(t *testing.T) {
	dir := t.TempDir()
	first := start(t, dir, childHold+"=1")
	if got := first.says(); got != "holds" {
		t.Fatalf("the first process says %q", got)
	}
	second := start(t, dir)
	if got := second.says(); got != "busy" {
		t.Errorf("beside it another process says %q", got)
	}
	second.ends()
	if w := worldOf(t, dir); len(w.sent) != 0 {
		t.Errorf("%d steps arrived", len(w.sent))
	}
	io.WriteString(first.in, "\n")
	done := first.says()
	first.ends()
	id, ok := strings.CutPrefix(done, "submitted published ")
	if !ok || !journal.ValidID(id) {
		t.Fatalf("the first process says %q", done)
	}
	third := start(t, dir)
	if got := third.says(); got != "replayed published "+id {
		t.Errorf("after it another process says %q", got)
	}
	third.ends()

	// And all at once, as it comes.
	dir = t.TempDir()
	var all sync.WaitGroup
	said := make([]string, 6)
	for i := range said {
		c := start(t, dir)
		all.Go(func() {
			said[i] = c.says()
			c.ends()
		})
	}
	all.Wait()
	submitted := 0
	for _, line := range said {
		switch {
		case strings.HasPrefix(line, "submitted published "):
			submitted++
		case line != "busy" && !strings.HasPrefix(line, "replayed published "):
			t.Errorf("a process says %q", line)
		}
	}
	w := worldOf(t, dir)
	if submitted != 1 || len(w.sent) != 4 {
		t.Errorf("%d processes submitted, and %d steps arrived", submitted, len(w.sent))
	}
}
