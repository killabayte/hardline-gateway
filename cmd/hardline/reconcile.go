package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/killabayte/hardline-gateway/internal/journal"
)

// ruling is what the owner wants to record.
type ruling struct {
	id      string
	step    int
	finding journal.Finding
}

var stepNumber = regexp.MustCompile(`^[1-9][0-9]?$`)

// parseRuling reads the command line of reconcile. Nothing of it is
// repeated in a refusal.
func parseRuling(args []string) (out ruling, problem string) {
	given := map[string]string{}
	var ids []string
	for i := 0; i < len(args); i++ {
		name, value, joined := strings.Cut(args[i], "=")
		switch name = strings.TrimPrefix(name, "-"); name {
		case "-step", "-outcome":
			if !joined {
				if i++; i == len(args) {
					return out, "-" + name + " needs a value"
				}
				value = args[i]
			}
			if _, twice := given[name]; twice {
				return out, "-" + name + " is given more than once"
			}
			given[name] = value
		default:
			if strings.HasPrefix(args[i], "-") {
				return out, "its options are --step and --outcome"
			}
			ids = append(ids, args[i])
		}
	}
	step, finding := given["-step"], journal.Finding(given["-outcome"])
	switch {
	case len(ids) != 1 || !journal.ValidID(ids[0]):
		return out, "it takes the identifier of one submission as log shows it, submission_ and 32 digits"
	case !stepNumber.MatchString(step):
		return out, "--step takes the number of a step as log shows it"
	case finding != journal.FoundPublished && finding != journal.FoundNotPublished:
		return out, "--outcome takes published or not-published"
	}
	n, _ := strconv.Atoi(step)
	return ruling{ids[0], n, finding}, ""
}

// unread reports whether a problem is that a journal could not be read.
func unread(err error) bool {
	var problem *journal.Problem
	return errors.As(err, &problem)
}

// runReconcile records what the owner found out of a step whose outcome is
// not known. It asks nothing of the forge and sends nothing there. The owner
// sees the step and confirms at the terminal. The journal of the change is
// taken meanwhile, so nothing is submitted for the change in between.
func (p *program) runReconcile(args []string) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
		fmt.Fprintf(p.stderr, "\n%s", usage)
		return exitOK
	}
	asked, problem := parseRuling(args)
	if problem != "" {
		return usageError(p.stderr, "reconcile: "+problem)
	}
	refuse := func(why string) int {
		fmt.Fprintf(p.stderr, "hardline: %s\nNothing was recorded.\n", why)
		return exitFailure
	}
	terminal, ok := p.stdin.(*os.File)
	if !ok || !term.IsTerminal(int(terminal.Fd())) {
		return refuse("reconcile needs a terminal, where the owner confirms what is recorded")
	}

	store := p.submissions()
	found, problems := find(store, asked.id)
	switch {
	case slices.ContainsFunc(problems, unread):
		// The one that was not read can have the submission, too.
		p.report(problems)
		return refuse("every journal has to be read to know which submission this is")
	case len(found) == 0:
		return refuse("there is no such submission")
	case len(found) > 1:
		return refuse("more than one journal has a submission with this identifier")
	}
	change, err := store.OpenFile(found[0].file)
	if err != nil {
		return refuse(err.Error())
	}
	defer change.Close()
	// What was read before the journal was taken may be another history.
	s, ok := change.History().Submission(asked.id)
	switch {
	case !ok:
		return refuse("the journal does not have the submission any more")
	case asked.step > len(s.Steps):
		return refuse("the submission has no such step")
	}
	switch step := s.Steps[asked.step-1]; {
	case step.Finding != "":
		return refuse("what became of the step is recorded already: " + string(step.Finding))
	case !step.Unresolved():
		return refuse("the outcome of the step is known: " + string(step.Outcome))
	}

	planned := s.Plan.Steps[asked.step-1]
	fmt.Fprintf(p.stderr, "%s\n", s.ID)
	target(p.stderr, s)
	fmt.Fprintf(p.stderr, "  %s\n", stepLine(s, asked.step-1))
	quoted(p.stderr, planned.Body)
	if asked.finding == journal.FoundPublished {
		fmt.Fprintln(p.stderr, "\nYou are about to record that this step TOOK EFFECT. Its plan is then never sent again.")
	} else {
		fmt.Fprintln(p.stderr, "\nYou are about to record that this step DID NOT take effect. A plan of which nothing took effect can then be submitted again.")
		fmt.Fprintln(p.stderr, "That you do not see it at the forge is not enough: a request without an answer may still arrive there, and a comment or an approval may have been taken away since. Where you cannot establish it, record nothing. The step stays open then.")
	}
	fmt.Fprint(p.stderr, "Type yes to record it: ")
	answer, err := bufio.NewReader(io.LimitReader(terminal, 1<<10)).ReadString('\n')
	if err != nil || strings.TrimRight(answer, "\r\n") != "yes" {
		fmt.Fprintln(p.stderr)
		return refuse("it was not confirmed")
	}
	if err := change.Reconcile(s.ID, asked.step, asked.finding); err != nil {
		fmt.Fprintf(p.stderr, "hardline: %v\n", err)
		if errors.Is(err, journal.ErrFull) {
			fmt.Fprintln(p.stderr, "Nothing was recorded.")
			return exitFailure
		}
		fmt.Fprintf(p.stderr, "The finding may be recorded or not. Look at it with: hardline log %s\n", s.ID)
		return exitFailure
	}
	fmt.Fprintf(p.stdout, "Recorded step %d of %s as %s.\n", asked.step, s.ID, asked.finding)
	return exitOK
}
