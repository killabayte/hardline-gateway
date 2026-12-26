package bitbucket

import (
	"context"
	"strconv"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

const (
	// MaxDiscussion is how many comments a discussion has at most that
	// Threads returns whole.
	MaxDiscussion = commentsPage

	// commentsPage is how many comments one page of a discussion holds at
	// most, which is the most that Bitbucket gives on one, and commentsQuery
	// the one query that asks for such a page.
	commentsPage  = 100
	commentsQuery = "pagelen=100"
	// maxStamp bounds a time as the forge writes it.
	maxStamp = 64
)

// Threads reads the discussion of a pull request as it is now: its first
// page of comments, and no other.
//
// No link of the answer is followed and no second page is asked for. Where
// the answer says that there are more comments than it holds, the discussion
// is returned with that gap. A comment that answers one which the page does
// not hold begins a thread of its own, and the discussion has that gap.
func (c *Client) Threads(ctx context.Context, change forge.ChangeRef) (forge.ThreadSet, error) {
	if c.repo == nil || *c.repo != change.Repo {
		return forge.ThreadSet{}, unsendable()
	}
	if !changeID.MatchString(change.Change) {
		return forge.ThreadSet{}, &forge.Refusal{Reason: forge.InvalidChange}
	}
	malformed := &forge.Refusal{Reason: forge.Malformed}

	var page struct {
		Values   *[]comment `json:"values"`
		Next     *string    `json:"next"`
		Previous *string    `json:"previous"`
		Page     *int64     `json:"page"`
		Size     *int64     `json:"size"`
		PageLen  *int64     `json:"pagelen"`
	}
	// The comments say nothing of their repository, so they are asked for
	// by its identity.
	if err := c.get(ctx, byID(*c.repo)+"pullrequests/"+change.Change+"/comments", commentsQuery, &page); err != nil {
		return forge.ThreadSet{}, refused(err)
	}
	if page.Values == nil || len(*page.Values) > commentsPage {
		return forge.ThreadSet{}, malformed
	}
	n := int64(len(*page.Values))
	// What the page says of itself has to fit a first page of that size.
	// What it does not say is not held against it.
	if page.Previous != nil || page.Page != nil && *page.Page != 1 ||
		page.PageLen != nil && (*page.PageLen < 1 || *page.PageLen > commentsPage || *page.PageLen < n) ||
		page.Size != nil && *page.Size < n {
		return forge.ThreadSet{}, malformed
	}
	more := page.Next != nil || page.Size != nil && *page.Size > n

	comments := make([]forge.Comment, 0, n)
	resolved := map[string]bool{}
	at := map[string]int{}
	for _, v := range *page.Values {
		read, settled, ok := v.read(change.Change)
		if _, twice := at[read.ID]; !ok || twice {
			return forge.ThreadSet{}, malformed
		}
		at[read.ID] = len(comments)
		resolved[read.ID] = settled
		comments = append(comments, read)
	}

	// first[i] is the place of the comment that begins the thread of
	// comment i: the comment itself where it answers none, or none that was
	// captured. A comment may come before the one that it answers.
	first := make([]int, len(comments))
	for i := range comments {
		of, steps := i, 0
		for {
			parent, captured := at[comments[of].Parent]
			if comments[of].Parent == "" || !captured {
				break
			}
			// More steps than there are comments: a comment answers
			// itself, by however many others.
			if of, steps = parent, steps+1; steps > len(comments) {
				return forge.ThreadSet{}, malformed
			}
		}
		first[i] = of
	}

	var set forge.ThreadSet
	threadOf := map[int]int{}
	detached := false
	for i, comment := range comments {
		if first[i] != i {
			continue
		}
		thread := forge.Thread{Comments: []forge.Comment{comment}, Resolution: forge.ThreadUnresolved}
		switch {
		case comment.Parent != "":
			// Whether the thread is settled is said by its beginning,
			// which is not here.
			thread.Detached, thread.Resolution, detached = true, forge.ThreadUnknown, true
		case resolved[comment.ID]:
			thread.Resolution = forge.ThreadResolved
		}
		threadOf[i] = len(set.Threads)
		set.Threads = append(set.Threads, thread)
	}
	for i, comment := range comments {
		if first[i] != i {
			thread := &set.Threads[threadOf[first[i]]]
			thread.Comments = append(thread.Comments, comment)
		}
	}
	if more {
		set.Gaps = append(set.Gaps, forge.MoreComments)
	}
	if detached {
		set.Gaps = append(set.Gaps, forge.DetachedReply)
	}
	return set, nil
}

// comment is one comment as the forge writes it. A member that is null is
// read as one that is not there. A member of another kind than its own makes
// the whole answer one that cannot be read.
type comment struct {
	Type   *string `json:"type"`
	ID     *int64  `json:"id"`
	Parent *struct {
		ID *int64 `json:"id"`
	} `json:"parent"`
	PullRequest *struct {
		ID *int64 `json:"id"`
	} `json:"pullrequest"`
	Content *struct {
		Raw *string `json:"raw"`
	} `json:"content"`
	User       *account  `json:"user"`
	CreatedOn  *string   `json:"created_on"`
	UpdatedOn  *string   `json:"updated_on"`
	Deleted    *bool     `json:"deleted"`
	Pending    *bool     `json:"pending"`
	Resolution *struct{} `json:"resolution"`
	Inline     *struct {
		Path      *string `json:"path"`
		From      *int64  `json:"from"`
		To        *int64  `json:"to"`
		StartFrom *int64  `json:"start_from"`
		StartTo   *int64  `json:"start_to"`
	} `json:"inline"`
}

// read returns the comment, and whether it carries a resolution. ok is false
// for a comment that is not one of the pull request, or that lacks what a
// comment has to have.
func (v *comment) read(change string) (read forge.Comment, resolved, ok bool) {
	if v.Type == nil || *v.Type != "pullrequest_comment" || v.ID == nil || *v.ID < 1 {
		return forge.Comment{}, false, false
	}
	read.ID = strconv.FormatInt(*v.ID, 10)
	// A comment that names its pull request names this one.
	if v.PullRequest != nil && v.PullRequest.ID != nil && strconv.FormatInt(*v.PullRequest.ID, 10) != change {
		return forge.Comment{}, false, false
	}
	if v.Parent != nil {
		if v.Parent.ID == nil || *v.Parent.ID < 1 || *v.Parent.ID == *v.ID {
			return forge.Comment{}, false, false
		}
		read.Parent = strconv.FormatInt(*v.Parent.ID, 10)
	}
	author, known := v.User.known()
	if !known {
		return forge.Comment{}, false, false
	}
	read.Author = author
	read.Deleted = v.Deleted != nil && *v.Deleted
	read.Pending = v.Pending != nil && *v.Pending
	// The text of a deleted comment is not kept, whatever the answer still
	// has of it. Every other comment has a text, which may be empty.
	if !read.Deleted {
		if v.Content == nil || v.Content.Raw == nil {
			return forge.Comment{}, false, false
		}
		read.Body = *v.Content.Raw
	}
	for _, stamp := range []struct {
		from *string
		to   *string
	}{{v.CreatedOn, &read.Created}, {v.UpdatedOn, &read.Updated}} {
		if stamp.from == nil {
			continue
		}
		if len(*stamp.from) > maxStamp {
			return forge.Comment{}, false, false
		}
		*stamp.to = *stamp.from
	}
	if v.Inline != nil {
		place := &forge.Inline{From: v.Inline.From, To: v.Inline.To, StartFrom: v.Inline.StartFrom, StartTo: v.Inline.StartTo}
		if v.Inline.Path != nil {
			if len(*v.Inline.Path) > maxPath {
				return forge.Comment{}, false, false
			}
			place.Path = *v.Inline.Path
		}
		read.Inline = place
	}
	return read, v.Resolution != nil, true
}
