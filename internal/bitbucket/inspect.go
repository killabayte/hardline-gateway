package bitbucket

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

var (
	// A pull request has a number. Nothing else becomes a part of a path.
	changeID = regexp.MustCompile(`\A[1-9][0-9]{0,9}\z`)
	// A revision as a pull request names it, which may be an abbreviation,
	// and a full one.
	revision     = regexp.MustCompile(`\A[0-9a-f]{7,40}\z`)
	fullRevision = regexp.MustCompile(`\A[0-9a-f]{40}\z`)
)

// ValidChange reports whether the text can be the identifier of a pull
// request: a number as Bitbucket writes one, without a sign, a leading zero
// or more than ten digits. It asks nobody.
func ValidChange(change string) bool { return changeID.MatchString(change) }

// Inspect reads what a pull request is now and returns its pin, what it says
// of itself, and the verdict that the account with the identity actor has
// given on it. The actor is named as this adapter names every account, in
// lower case, and nothing is asked for another spelling: whoever compares
// the actor with the author of the change compares two texts.
//
// A pull request names its two revisions by twelve characters. The pin
// holds full identities, and each is tied to the pull request twice: the
// forge resolves the abbreviation to a commit of the bound repository, and
// the branch that the pull request names on that side ends at that commit.
// Where the two disagree, the revision is not resolved.
func (c *Client) Inspect(ctx context.Context, change forge.ChangeRef, actor string) (forge.State, error) {
	if c.repo == nil || *c.repo != change.Repo || !identity.MatchString(actor) || actor != strings.ToLower(actor) {
		return forge.State{}, unsendable()
	}
	if !changeID.MatchString(change.Change) {
		return forge.State{}, &forge.Refusal{Reason: forge.InvalidChange}
	}

	var pr struct {
		Type        *string `json:"type"`
		ID          *int64  `json:"id"`
		State       *string `json:"state"`
		Source      *side   `json:"source"`
		Destination *side   `json:"destination"`
		// What the pull request says of itself: its author's text.
		Title       *string `json:"title"`
		Description *string `json:"description"`
		Summary     *struct {
			Raw *string `json:"raw"`
		} `json:"summary"`
		Author       *account       `json:"author"`
		Participants *[]participant `json:"participants"`
	}
	if err := c.get(ctx, byName(*c.repo)+"pullrequests/"+change.Change, "", &pr); err != nil {
		return forge.State{}, refused(err)
	}
	if pr.Type == nil || *pr.Type != "pullrequest" || pr.ID == nil || strconv.FormatInt(*pr.ID, 10) != change.Change || pr.State == nil {
		return forge.State{}, &forge.Refusal{Reason: forge.Malformed}
	}
	switch *pr.State {
	case "OPEN":
	case "MERGED", "DECLINED", "SUPERSEDED":
		return forge.State{}, &forge.Refusal{Reason: forge.NotOpen}
	default:
		return forge.State{}, &forge.Refusal{Reason: forge.Malformed}
	}
	// None of this is needed, and what is not there is not known. An
	// author with an identity that is none is not an answer to go by.
	var meta forge.Meta
	author, ok := pr.Author.known()
	if !ok {
		return forge.State{}, &forge.Refusal{Reason: forge.Malformed}
	}
	meta.Author = author
	if pr.Title != nil {
		meta.Title = *pr.Title
	}
	switch {
	case pr.Summary != nil && pr.Summary.Raw != nil:
		meta.Description = *pr.Summary.Raw
	case pr.Description != nil:
		meta.Description = *pr.Description
	}
	verdict, ok := verdictOf(pr.Participants, actor)
	if !ok {
		return forge.State{}, &forge.Refusal{Reason: forge.Malformed}
	}
	// The destination says which repository the name leads to.
	if pr.Destination == nil || pr.Source == nil {
		return forge.State{}, &forge.Refusal{Reason: forge.Malformed}
	}
	switch of, ok := pr.Destination.repository(); {
	case !ok:
		return forge.State{}, &forge.Refusal{Reason: forge.Malformed}
	case of != c.repo.ID:
		return forge.State{}, &forge.Refusal{Reason: forge.WrongRepository}
	}
	// A source whose repository is gone has none in the answer.
	if pr.Source.Repository == nil {
		return forge.State{}, &forge.Refusal{Reason: forge.ForeignSource}
	}
	switch of, ok := pr.Source.repository(); {
	case !ok:
		return forge.State{}, &forge.Refusal{Reason: forge.Malformed}
	case of != c.repo.ID:
		return forge.State{}, &forge.Refusal{Reason: forge.ForeignSource}
	}
	sourceBranch, sourceNamed, ok := pr.Source.names()
	if !ok {
		return forge.State{}, &forge.Refusal{Reason: forge.Malformed}
	}
	targetBranch, targetNamed, ok := pr.Destination.names()
	if !ok || targetBranch == sourceBranch {
		return forge.State{}, &forge.Refusal{Reason: forge.Malformed}
	}

	source, err := c.resolve(ctx, sourceNamed)
	if err != nil {
		return forge.State{}, err
	}
	destination, err := c.resolve(ctx, targetNamed)
	if err != nil {
		return forge.State{}, err
	}
	tips, err := c.tips(ctx, sourceBranch, targetBranch)
	if err != nil {
		return forge.State{}, err
	}
	if tips[sourceBranch] != source || tips[targetBranch] != destination {
		return forge.State{}, &forge.Refusal{Reason: forge.Unresolved}
	}

	return forge.State{Meta: meta, Verdict: verdict, Pin: forge.Pin{
		Repo:         *c.repo,
		Change:       change.Change,
		Source:       source,
		Destination:  destination,
		SourceBranch: sourceBranch,
		TargetBranch: targetBranch,
		Semantics:    forge.Topic,
	}}, nil
}

// account is an account as an answer names it.
type account struct {
	UUID        *string `json:"uuid"`
	DisplayName *string `json:"display_name"`
}

// known returns what the answer says of the account: its identity in lower
// case and the name that it shows, each only where the answer has it. ok is
// false when the answer gives an identity that is none.
func (a *account) known() (of forge.Account, ok bool) {
	if a == nil {
		return forge.Account{}, true
	}
	if a.UUID != nil {
		if !identity.MatchString(*a.UUID) {
			return forge.Account{}, false
		}
		of.ID = strings.ToLower(*a.UUID)
	}
	if a.DisplayName != nil {
		of.Name = *a.DisplayName
	}
	return of, true
}

// participant is one account that has to do with a pull request, with what
// it has said of it.
type participant struct {
	Type     *string  `json:"type"`
	User     *account `json:"user"`
	Approved *bool    `json:"approved"`
	// State is a text or null, and it has to be there: null says that the
	// account has given no verdict, and a member that is missing says
	// nothing.
	State jsontext.Value `json:"state"`
}

// verdictOf returns the verdict of the account with the identity actor. ok
// is false when the list does not show one
// beyond doubt: a list that is missing, an entry without an identity or with
// one that another entry has, and an entry whose two members about the
// verdict are missing, unknown or contradict each other. Every entry has to
// be sound, also that of another account.
//
// An account that a sound list does not name has given no verdict.
func verdictOf(participants *[]participant, actor string) (verdict forge.Verdict, ok bool) {
	if participants == nil {
		return "", false
	}
	verdict = forge.VerdictNone
	seen := map[string]bool{}
	for _, p := range *participants {
		of, sound := p.User.known()
		if !sound || of.ID == "" || seen[of.ID] || p.Approved == nil {
			return "", false
		}
		seen[of.ID] = true
		// The state stays empty where it is null.
		var state string
		if kind := p.State.Kind(); kind != 'n' && kind != '"' || json.Unmarshal(p.State, &state) != nil || kind == '"' && state == "" {
			return "", false
		}
		var given forge.Verdict
		switch {
		case state == "" && !*p.Approved:
			given = forge.VerdictNone
		case state == "approved" && *p.Approved:
			given = forge.VerdictApproved
		case state == "changes_requested" && !*p.Approved:
			given = forge.VerdictChangesRequested
		default:
			return "", false
		}
		if of.ID == actor {
			verdict = given
		}
	}
	return verdict, true
}

// side is one end of a pull request.
type side struct {
	Repository *struct {
		UUID *string `json:"uuid"`
	} `json:"repository"`
	Branch *struct {
		Name *string `json:"name"`
	} `json:"branch"`
	Commit *struct {
		Hash *string `json:"hash"`
	} `json:"commit"`
}

// repository returns the identity of the repository of the side, in lower
// case. ok is false when the answer does not give one.
func (s *side) repository() (id string, ok bool) {
	if s.Repository == nil || s.Repository.UUID == nil || !identity.MatchString(*s.Repository.UUID) {
		return "", false
	}
	return strings.ToLower(*s.Repository.UUID), true
}

// names returns the branch of the side, exactly as the answer has it, and
// the revision as the answer names it.
func (s *side) names() (branch, named string, ok bool) {
	if s.Branch == nil || s.Branch.Name == nil || *s.Branch.Name == "" {
		return "", "", false
	}
	if s.Commit == nil || s.Commit.Hash == nil || !revision.MatchString(*s.Commit.Hash) {
		return "", "", false
	}
	return *s.Branch.Name, *s.Commit.Hash, true
}

// resolve returns the full revision that the forge has for the revision as
// a pull request names it.
//
// That the forge found exactly one commit for an abbreviation is its word
// alone, so what resolve returns is a candidate until the branch confirms
// it.
func (c *Client) resolve(ctx context.Context, named string) (string, error) {
	if fullRevision.MatchString(named) {
		return named, nil
	}
	var commit struct {
		Type       *string `json:"type"`
		Hash       *string `json:"hash"`
		Repository *struct {
			UUID *string `json:"uuid"`
		} `json:"repository"`
	}
	if err := c.get(ctx, byName(*c.repo)+"commit/"+named, "", &commit); err != nil {
		var failed *Error
		if errors.As(err, &failed) && failed.Kind == NotFound {
			return "", &forge.Refusal{Reason: forge.Unresolved, Cause: failed}
		}
		return "", refused(err)
	}
	if commit.Type == nil || *commit.Type != "commit" || commit.Hash == nil || commit.Repository == nil || commit.Repository.UUID == nil {
		return "", &forge.Refusal{Reason: forge.Malformed}
	}
	if !fullRevision.MatchString(*commit.Hash) || !strings.HasPrefix(*commit.Hash, named) || strings.ToLower(*commit.Repository.UUID) != c.repo.ID {
		return "", &forge.Refusal{Reason: forge.Unresolved}
	}
	return *commit.Hash, nil
}

// tips returns the full revisions that the two branches end at now.
//
// The request is narrowed to the two names. What counts is the answer: it
// has to hold each of the two branches once, of the bound repository, and
// nothing else, on a page that is the first and the only one by all that it
// says of itself. So a filter that the forge read otherwise than it was
// meant gives a refusal and never another branch.
func (c *Client) tips(ctx context.Context, source, target string) (map[string]string, error) {
	filter := `name = "` + literal(source) + `" OR name = "` + literal(target) + `"`
	var page struct {
		Values *[]struct {
			Type   *string `json:"type"`
			Name   *string `json:"name"`
			Target *struct {
				Hash       *string `json:"hash"`
				Repository *struct {
					UUID *string `json:"uuid"`
				} `json:"repository"`
			} `json:"target"`
		} `json:"values"`
		Next     *string `json:"next"`
		Previous *string `json:"previous"`
		Page     *int64  `json:"page"`
		Size     *int64  `json:"size"`
		PageLen  *int64  `json:"pagelen"`
	}
	if err := c.get(ctx, byID(*c.repo)+"refs/branches", "q="+url.QueryEscape(filter), &page); err != nil {
		return nil, refused(err)
	}
	if page.Values == nil {
		return nil, &forge.Refusal{Reason: forge.Malformed}
	}
	if page.Next != nil {
		return nil, &forge.Refusal{Reason: forge.Unresolved}
	}
	// Two branches on a page that is not the whole list show neither that
	// they are the only ones of their names nor that they are all.
	if !onlyPage(page.Previous, page.Page, page.Size, page.PageLen, len(*page.Values)) {
		return nil, &forge.Refusal{Reason: forge.Malformed}
	}
	tips := map[string]string{}
	for _, branch := range *page.Values {
		if branch.Type == nil || *branch.Type != "branch" || branch.Name == nil || branch.Target == nil || branch.Target.Hash == nil {
			return nil, &forge.Refusal{Reason: forge.Malformed}
		}
		_, twice := tips[*branch.Name]
		of := branch.Target.Repository
		if twice || *branch.Name != source && *branch.Name != target ||
			!fullRevision.MatchString(*branch.Target.Hash) ||
			of == nil || of.UUID == nil || strings.ToLower(*of.UUID) != c.repo.ID {
			return nil, &forge.Refusal{Reason: forge.Unresolved}
		}
		tips[*branch.Name] = *branch.Target.Hash
	}
	if len(tips) != 2 {
		return nil, &forge.Refusal{Reason: forge.Unresolved}
	}
	return tips, nil
}

// literal writes a name as the inside of a quoted text of a filter. The
// encoding of the query is another step, done on the whole filter.
func literal(name string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name)
}

// unsendable is the refusal of a request that this client does not send:
// for another repository than its own, or with a revision that is not one.
func unsendable() error {
	return &forge.Refusal{Reason: forge.Unavailable, Cause: &Error{Kind: Destination}}
}

// refused turns the failure of a request into the refusal of a capture.
// The cause that it keeps is an error of this package, whose text is fixed.
func refused(err error) error {
	var failed *Error
	if !errors.As(err, &failed) {
		failed = &Error{Kind: Connection}
	}
	switch {
	case failed.Kind == Malformed:
		return &forge.Refusal{Reason: forge.Malformed}
	case failed.Kind == TooLarge, failed.Kind == Status && failed.Status == statusGaveUp:
		return &forge.Refusal{Reason: forge.TooLarge, Cause: failed}
	default:
		return &forge.Refusal{Reason: forge.Unavailable, Cause: failed}
	}
}

// statusGaveUp is what Bitbucket answers when a diff or the list of its
// files took it too long, which it documents for large ones.
const statusGaveUp = 555
