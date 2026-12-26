package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/killabayte/hardline-gateway/internal/journal"
)

// submissions returns the journals of the user.
func (p *program) submissions() *journal.Store {
	return journal.New(p.journal, rand.Reader, time.Now)
}

// kept is one submission with the name of the journal that has it.
type kept struct {
	journal.Submission
	file string
}

// each reads the journals one after the other, and gives every submission to
// visit. A journal that cannot be read does not hide the others: what is
// wrong with it is returned.
func each(store *journal.Store, visit func(kept)) (problems []error) {
	names, others, err := store.Names()
	if err != nil {
		return []error{err}
	}
	for _, name := range names {
		history, err := store.Read(name)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		for _, s := range history.Submissions() {
			visit(kept{s, name})
		}
	}
	for _, name := range others {
		problems = append(problems, fmt.Errorf("the file %q in the directory of the journals is not a journal", name))
	}
	return problems
}

// find returns the submissions with the identifier. There is one at most,
// unless somebody copied a journal.
func find(store *journal.Store, id string) (found []kept, problems []error) {
	problems = each(store, func(s kept) {
		if s.ID == id {
			found = append(found, s)
		}
	})
	return found, problems
}

// runLog shows what was submitted. It reads the journals alone: no
// configuration, no token, and nothing of the forge.
func (p *program) runLog(args []string) int {
	switch {
	case len(args) == 1 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help"):
		fmt.Fprintf(p.stderr, "\n%s", usage)
		return exitOK
	case len(args) > 1:
		return usageError(p.stderr, "log takes at most the identifier of one submission")
	case len(args) == 1 && !journal.ValidID(args[0]):
		return usageError(p.stderr, "log takes the identifier of a submission as log shows it, submission_ and 32 digits")
	}
	store := p.submissions()
	if len(args) == 1 {
		found, problems := find(store, args[0])
		for _, s := range found {
			show(p.stdout, s.Submission)
		}
		if len(found) == 0 {
			fmt.Fprintln(p.stderr, "hardline: there is no such submission in the journals that could be read")
			p.report(problems)
			return exitFailure
		}
		return p.report(problems)
	}

	var all []journal.Submission
	problems := each(store, func(s kept) {
		// The texts are not shown here, and those of every journal together
		// are not kept.
		for i := range s.Plan.Steps {
			s.Plan.Steps[i].Body = ""
		}
		all = append(all, s.Submission)
	})
	if len(all) == 0 && len(problems) == 0 {
		fmt.Fprintln(p.stdout, "Nothing was submitted yet.")
	}
	slices.Reverse(all)
	slices.SortStableFunc(all, func(a, b journal.Submission) int { return b.At.Compare(a.At) })
	for i, s := range all {
		if i > 0 {
			fmt.Fprintln(p.stdout)
		}
		summarize(p.stdout, s)
	}
	return p.report(problems)
}

// report says what could not be read, and returns the exit status for it.
func (p *program) report(problems []error) int {
	for _, problem := range problems {
		fmt.Fprintf(p.stderr, "hardline: %v\n", problem)
	}
	if len(problems) == 0 {
		return exitOK
	}
	if slices.ContainsFunc(problems, func(err error) bool { return errors.Is(err, journal.ErrBusy) }) {
		fmt.Fprintln(p.stderr, "A journal is in use while something is submitted or reconciled. Run the command again in a moment.")
	}
	fmt.Fprintln(p.stderr, "The history is not shown whole.")
	return exitFailure
}

const clock = "2006-01-02 15:04:05 UTC"

// summarize shows a submission without its texts. Every text that is not
// one of this program is quoted, so that it cannot steer the terminal.
func summarize(w io.Writer, s journal.Submission) {
	fmt.Fprintf(w, "%s  %s  %s  %s\n", s.ID, s.At.Format(clock), s.Plan.Mode, s.Result())
	fmt.Fprintf(w, "  change %q of %q, configured as %q\n", s.Plan.Pin.Change, s.Plan.Pin.Repo.Name, s.Alias)
	if s.Live() {
		fmt.Fprintf(w, "  stopped: %s, verification: %s\n", s.Stop, verified(s))
	}
	for i := range s.Steps {
		fmt.Fprintf(w, "  %s\n", stepLine(s, i))
	}
	pending(w, s)
}

func verified(s journal.Submission) string {
	if s.Verification == nil {
		return "none was recorded"
	}
	text := string(s.Verification.Result)
	if len(s.Verification.Differs) > 0 {
		text += ", differs: " + joined(s.Verification.Differs)
	}
	if len(s.Verification.Missing) > 0 {
		text += ", not seen: " + joined(s.Verification.Missing)
	}
	return text
}

func joined(subjects []journal.Subject) string {
	names := make([]string, len(subjects))
	for i, subject := range subjects {
		names[i] = string(subject)
	}
	return strings.Join(names, " ")
}

func stepLine(s journal.Submission, i int) string {
	step := s.Steps[i]
	line := fmt.Sprintf("%d %s: %s", i+1, s.Plan.Steps[i].Kind, step.Outcome)
	if step.Reason != "" {
		line += " (" + string(step.Reason) + ")"
	}
	if step.RemoteID != "" {
		line += fmt.Sprintf(", %q at the forge", step.RemoteID)
	}
	if step.Finding != "" {
		line += fmt.Sprintf(", found %s by the owner on %s", step.Finding, step.Found.Format(clock))
	}
	return line
}

// pending says what the owner has to do about a submission, where there is
// something.
func pending(w io.Writer, s journal.Submission) {
	if step, ok := s.Unresolved(); ok {
		fmt.Fprintf(w, "  Step %d may have taken effect. Nothing else is submitted for this change until you have looked at it at the forge and recorded what you found.\n", step)
		for _, one := range []struct {
			when    string
			finding journal.Finding
		}{{"It took effect", journal.FoundPublished}, {"You established that it did not", journal.FoundNotPublished}} {
			fmt.Fprintf(w, "  %s:\n    hardline reconcile %s --step %d --outcome %s\n", one.when, s.ID, step, one.finding)
		}
	}
}

// show shows all of a submission.
func show(w io.Writer, s journal.Submission) {
	pin := s.Plan.Pin
	fmt.Fprintf(w, "%s\n  submitted      %s\n", s.ID, s.At.Format(clock))
	if s.Ended.IsZero() {
		fmt.Fprintf(w, "  ended          no end was recorded\n")
	} else {
		fmt.Fprintf(w, "  ended          %s\n", s.Ended.Format(clock))
	}
	fmt.Fprintf(w, "  mode           %s\n  result         %s\n  stopped        %s\n", s.Plan.Mode, s.Result(), s.Stop)
	if s.Live() {
		fmt.Fprintf(w, "  verification   %s\n", verified(s))
		if s.Verification != nil {
			for _, o := range s.Verification.Observed {
				fmt.Fprintf(w, "  observed       source %q, destination %q, base %q, verdict %q\n", o.Source, o.Destination, o.Base, o.Verdict)
			}
		}
	}
	fmt.Fprintf(w, "  plan           %s\n", s.PlanID)
	target(w, s)
	fmt.Fprintf(w, "  author         %q\n  verdict before %s\n", s.Author, s.Plan.Verdict)
	fmt.Fprintf(w, "  branches       %q into %q, compared as %q, base %q\n", pin.SourceBranch, pin.TargetBranch, pin.Semantics, pin.Base)
	fmt.Fprintf(w, "  allowed        %q\n  disclosure     %v\n", s.Plan.Grants, s.Plan.Disclosure)
	c := s.Coverage
	discussion := "in part"
	if c.DiscussionCaptured {
		discussion = "whole"
	}
	fmt.Fprintf(w, "  coverage       complete: %v; files %d, with gaps %d, delivered %d, not read %d; discussion captured %s, pages %d, delivered %d\n",
		c.Complete, c.Files, c.FilesWithGaps, c.PatchesDelivered, c.UnreadFiles, discussion, c.Pages, c.PagesDelivered)
	for i := range s.Steps {
		fmt.Fprintf(w, "  %s\n", stepLine(s, i))
		quoted(w, s.Plan.Steps[i].Body)
	}
	pending(w, s)
}

// target shows whose submission it is, and what it is about.
func target(w io.Writer, s journal.Submission) {
	pin := s.Plan.Pin
	fmt.Fprintf(w, "  account        %q at %q\n", s.Plan.Actor, s.Plan.Provider)
	fmt.Fprintf(w, "  repository     %q, %q, configured as %q\n", pin.Repo.Name, pin.Repo.ID, s.Alias)
	fmt.Fprintf(w, "  change         %q\n  source         %q\n  destination    %q\n", pin.Change, pin.Source, pin.Destination)
}

// quoted shows a text line by line, each in quotes.
func quoted(w io.Writer, text string) {
	for line := range strings.Lines(text) {
		fmt.Fprintf(w, "      %q\n", line)
	}
}
