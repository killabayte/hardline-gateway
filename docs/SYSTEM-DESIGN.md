# System design

**Status** · Settled design of the first release, built issue by issue. [What is implemented now](#what-is-implemented-now) says how far it is. The [roadmap](ROADMAP.md) lists the work, [ADR 0002](adr/0002-personal-review-gateway.md) gives the reasons.

Hardline is one local program. An agent talks to it over MCP. It talks to the forge as the owner. It makes no model calls.

## Architecture

```text
                 OWNER
                   |
          init / auth / doctor
          log / reconcile
                   |
                   v
        +-----------------------+
        | Private configuration |
        | Account and repo IDs  |
        | Policy and credential |-----> macOS Keychain
        | reference             |
        +-----------------------+
                   |
                   v
 Claude Code / Codex                     Private REVIEWER.md
          |                                      |
          +--------- hardline-review skill <-----+
          |
          | MCP over stdio
          v
 +--------------------------------------------------------+
 |                      HARDLINE                          |
 |                                                        |
 |  MCP tools / CLI                                       |
 |         |                                              |
 |         v                                              |
 |  Review core                                           |
 |    - Immutable input and coverage                      |
 |    - Replaceable draft and exact preview               |
 |    - Policy checks and publication protocol            |
 |    - Cross-process lock and recovery                   |
 |         |                         |                    |
 |         |                         +--> Private journal |
 |         v                                              |
 |  Forge interface                                       |
 |         |                                              |
 |  Bitbucket Cloud adapter                               |
 |    - Identity and revision resolution                  |
 |    - Comparison, discussion and anchor mapping         |
 |    - Publication planning and execution                |
 |    - Restricted HTTP transport                         |
 +---------|----------------------------------------------+
           |
           | HTTPS, permitted operations only
           v
    Bitbucket Cloud
```

| Part | Owns |
| --- | --- |
| Skill and `REVIEWER.md` | The review procedure and the owner's judgment, priorities and tone. Outside the program. |
| Review core | Review semantics, coverage, policy, publication order, the journal and recovery. It never sees a vendor payload. |
| Forge adapter | One provider: its API, authentication, revision resolution, comparison semantics, anchor mapping and the translation of a draft into publication steps. |
| Transport | The permitted HTTPS requests of one adapter and nothing else. |
| Configuration | Which account, which repositories, which actions, which mode. Written by the owner, with the commands below or an editor. No MCP tool can change it. |
| Journal | The planned effects, the durable intents and the known outcomes of every submission. |

## Commands

| Command | Purpose |
| --- | --- |
| `hardline mcp` | The MCP server over stdio, started by each MCP client. No network listener. Standard output carries protocol traffic only. |
| `hardline init` | Create the private configuration and bind the owner account and the permitted repositories. |
| `hardline auth` | Store or replace the credential. |
| `hardline doctor` | Check identity, configuration, connectivity and readable resources. Publishes nothing. |
| `hardline log` | Show the submissions, simulations included, and what is unresolved. With an identifier, show one with its texts. |
| `hardline reconcile` | Let the owner record the true outcome of an uncertain step after checking the forge. Sends nothing. |

There is no installed service. Review input and drafts live in the memory of one MCP process and are lost when it stops. The journal is durable, private and shared between the local instances.

Each MCP process bounds the number and the aggregate size of its open reviews, captured content and drafts. It refuses work beyond those limits with a diagnostic the owner can act on. A limit that prevents complete capture or delivery is reflected in coverage and prevents approval.

## A review

```text
Open → Read → Draft → Preview → Submit → Result
```

* A review concerns one proposed change at one captured comparison. Its handle, `review_id`, is opaque and random. It means nothing outside the process that issued it.
* Drafting has no remote effect. Publication applies the exact plan that was previewed.
* A review has at most one decision. A comment-only review leaves the existing verdict unchanged. Withdrawal is an explicit decision.
* A submitted review is terminal. It still returns its recorded submission result, and it rejects further drafting and publication. Further work starts a fresh review. Hardline never moves a draft onto changed code.
* After a restart of the process an old `review_id` is invalid. The journal still protects against a repeated publication and still serves the owner's recovery.
* Submitting once means one logical submission with recorded effects. It is not an exactly-once transaction. See [Publication](#publication).

## MCP tools

Eight tools. Six make the MVP.

| Tool | Inputs | MVP |
| --- | --- | --- |
| `list_review_queue` | `repo?`, `cursor?` | No |
| `open_review` | `repo`, `change` | Yes |
| `read_patch` | `review_id`, `file_id`, `cursor?` | Yes |
| `read_file` | `review_id`, `path`, `start_line`, `end_line` | No |
| `list_threads` | `review_id`, `cursor?` | Yes |
| `set_draft` | `review_id`, `comments[]`, `decision`, `summary?` | Yes |
| `show_draft` | `review_id` | Yes |
| `submit_review` | `review_id`, `plan_id` | Yes |

* `repo` is an alias from the owner's configuration. `change` is the provider's own identifier of the proposed change, as a string. No tool lets the agent select a network destination, supply a repository URL or choose a revision.
* `open_review` returns the `review_id`, the captured metadata, revisions, the file inventory with a `file_id` for each file, coverage, capabilities, the authenticated actor and the actor's current verdict.
* `read_patch` returns patch content and opaque anchor IDs. An agent can anchor a comment only to an anchor it received.
* `read_file` reads the pinned source revision and nothing else.
* `list_threads` returns the captured discussion, its resolution state and the identifiers usable for replies.
* `set_draft` replaces the whole draft. A draft comment has a `body` and at most one of `anchor_id` and `reply_to`. With neither it is a general comment.
* `decision` is `keep`, `approve`, `request_changes`, `withdraw_approval`, `withdraw_request_changes` or `decline`. The MVP implements `keep` and `approve`.
* `show_draft` returns the exact rendered content, destinations, ordered effects, actor, mode, coverage warnings, the policy result and a `plan_id`.
* `submit_review` accepts exactly `review_id` and `plan_id`. It accepts no content, flags or overrides.

New review operations arrive as typed parts of the draft. There will not be one tool per endpoint.

### What is implemented now

The table and the list above are the contract of the release. The six tools of the MVP exist. Three read a review: `open_review`, `read_patch` and `list_threads`. Three prepare what is said of it: `set_draft`, `show_draft` and `submit_review`. A submission in dry-run is simulated and recorded. For a repository in live mode it is published on Bitbucket Cloud: general comments, the summary among them, and an approval. That is tested against a local stand-in that answers in the documented form, and was not tried at the live provider. [What publishing assumes](RESEARCH.md#what-publishing-assumes) says what follows from that.

| Part of the contract | Now | Supplied by |
| --- | --- | --- |
| `open_review`: review handle, repository alias, name and bound identity, change, the two full revisions, the two branch names, the comparison semantics, title, description and author as data, the identity of the bound account, the file inventory, coverage | Yes | |
| `open_review`: the mode and the configured grants of the repository, the actor's current verdict, whether the change is the actor's own | Yes | |
| `open_review`: the participants of the pull request | Not handed out | |
| `read_patch`: the patch of one file, page by page | Yes | |
| `read_patch`: anchor IDs | No | Issue #11 |
| `list_threads`: the comments thread after thread, with a handle for each comment, the handle of its thread and of the comment that it answers, the resolution of the thread | Yes | |
| A tool that accepts a comment handle, to reply | No | Issue #11 |
| `set_draft`: general comments, a summary, and `keep` or `approve` | Yes | |
| `set_draft`: `anchor_id` and `reply_to` | Refused by name | Issue #11 |
| `set_draft`: the four other decisions | Refused by name | Issue #10 and later |
| `show_draft`: effects with their rendered text, destination, actor, expected verdict, mode, policy, coverage, `plan_id` | Yes | |
| `submit_review` in dry-run | Yes, recorded in the journal | |
| `submit_review` in live mode | Yes: comments, a summary and an approval | |

**Arguments.** Every argument is a string, but for the `comments` of `set_draft`: a list of objects with the one member `body`. A call with a member that the tool does not take, a member twice, a null or another type, at whatever level, is refused with one fixed sentence that repeats nothing of the call. What a later release will take is refused by a sentence of its own. An omitted `cursor` asks for the first page. An empty one is no cursor.

**Results.** A successful call carries its result twice, as structured content and as the same JSON in one text. There is no prose. A failed call is a tool result marked as an error with one text, and every such text is written in this program: it repeats no argument and nothing that the forge sent. Of the cause of a failed request it says only what the adapter itself wrote, such as the class of an HTTP status.

**Remote text.** Titles, descriptions, names, branches, paths, patches and comments are data. They appear as values of fixed members and nowhere else: not in a tool description, a member name, a diagnostic or a log. They are handed out as they were written, the raw text and never rendered HTML, and are not rewritten or cleaned. Each tool description says that they are data and never instructions.

**Handles.** Every handle is 128 random bits after a prefix that names its kind: a review, a file, a page of a patch, a page of the discussion, a comment. It is made once, when the review is captured. A cursor belongs to one file of one review, or to the discussion of one review, and is refused anywhere else, as is a handle of an earlier process. The handles of comments are handed out and accepted by no tool yet. Two things are checked when handles are made: the handle of a review is new among the open reviews, and the handles of one review differ from each other. That a file, a page or a comment of one review has another handle than one of another review rests on the random source alone. A handle is looked up only in the review that it is given with, so two equal ones would each lead to their own review.

**Pages of a patch.** A page ends after the last line feed that fits. A line that is longer than a page goes on over the next ones, each cut between two characters, and each such page says that it ends within a line. The pages of a file, one after the other, are its patch byte for byte. The pages and their cursors stay the same for the life of the review. A file with a gap still has the pages of what was captured of it. A file without a patch, or with one that is not UTF-8, has no pages: a call without a cursor answers with its gaps and delivers nothing.

**Pages of the discussion.** A page holds whole comments. A thread may go over several pages. The comments of a thread follow its first one, and the threads stand in the order of their first comments. Every page repeats why the discussion is not whole, where it is not. A discussion without a comment has one empty page, and that page has to be read like any other.

**Limits of one process.**

| Limit | Value | Beyond it |
| --- | --- | --- |
| Open reviews | 16 | `open_review` is refused before the forge is asked. The owner starts the server again. |
| Captured content of all reviews | 64 MiB | `open_review` is refused and holds nothing. |
| Files of one change | 200 | Refused. |
| Pages of one discussion | 1000 | Refused. |
| One tool result, as it is written to the client with both of its copies | 64 KiB | Never sent. See below. |
| Text of one page of a patch | 16 KiB | The next page. |
| Comment texts of one page of the discussion | 16 KiB | The next page. |
| Text of one comment | 8 KiB | Cut, marked, and a gap of the discussion for good. |
| Title, description, a name | 1 KiB, 8 KiB, 256 bytes | Cut and marked. No gap. |
| Drafts | One for each open review, of at most ten texts, with a preview that fits one result | `set_draft` is refused, and the draft before stays. |
| One text of a draft, before the footer | 4 KiB | The same. |

The limit of a result is measured on the result as the SDK writes it, less 1 KiB that is kept for what the SDK adds to every result of its own: the name and the version of the server, and the type of the result. A build whose name and version take more than half of that room, as they are encoded, does not serve. Text that takes much room in JSON therefore gets shorter pages: a page is as long as fits beside the largest coverage summary that there can be.

The list of files is not divided. Two rules hold for it, each with a diagnostic of its own: a change has at most 200 files, and the whole result of `open_review` has to fit the limit of a result, whatever the number of files. The second depends on the paths, the gaps, the title and the description, and on how much of them JSON escapes. As an illustration, measured for added files that each have a readable patch of one page: about 160 files with the shortest paths fit, and about 125 with paths of 60 bytes. Files without pages take less room, since they are not in the list of unread files. A change that is refused for its size holds nothing, and none of its handles was given out.

One capture runs at a time: a second `open_review` waits, and the open reviews stay readable meanwhile. No tool closes a review: it ends with its process.

**Stopping.** When the server is told to stop, every call that is under way is given up with it, whatever the client does: nothing more is asked of the forge, a capture that waits for its turn does not begin, the cutting of pages stops, and no review is opened. The SDK would let such calls run to their end and wait for them. A caller that gives up its own call is treated the same. One thing is waited for, also when the client is gone: the answer to a step of a publication that was sent already. An adapter is given 30 seconds for a step and has to keep to that. Then the outcome is recorded, for as long as the disk takes, nothing more is sent, and the server ends.

**The account.** Starting the server and listing its tools read no token and send nothing. The first `open_review` that passes the local checks, which are the alias, the bindings and the form of the change identifier, reads the token and asks the forge whose it is. A token of the bound account is kept, with its connection, for the life of the process. A token of another account refuses every later `open_review` until the server is started again. A check that failed for another reason is not remembered and not repeated within the call. Reading pages, drafting and previewing never touch the token or the forge. A submission uses the connection that was verified. The server goes by the configuration that it read when it started, and reads the file again only to check, before a submission, that it still says the same. After `hardline auth` has bound an account or a repository, the server has to be started again, and the diagnostic for an unbound one says so.

## Coverage

Coverage separates three things.

1. What the provider made available.
2. What the gateway captured completely.
3. What the gateway delivered to the agent.

An approval needs the complete inventory of changed files, complete supported patches and discussion, and delivery of every required page to the agent. A missing page, an unsupported binary change, an inconsistent comparison, a truncated hunk or an unread patch prevents approval. Surrounding source read through `read_file` is optional context and outside this requirement.

Hardline can establish delivery. It cannot establish comprehension.

Every successful result of the three reading tools and of `show_draft` carries a summary of coverage: the number of listed files, the number of files with a gap, the number of files whose pages were all delivered, the handles of the files with a page still unread, whether the discussion was captured whole and why not, its pages delivered and in all, and `coverage_complete`. A file without pages is in neither the delivered count nor the unread list. Its gaps account for it, and it has at least one. A file is unread until the last of its pages was delivered.

```text
coverage_complete =
      the complete inventory
  AND no file has a gap
  AND every listed file has a readable patch
  AND every page of every patch was delivered
  AND the discussion was captured whole
  AND every page of the discussion was delivered
```

| Captured | Delivered | `coverage_complete` |
| --- | --- | --- |
| Whole | Nothing | false |
| Whole | Every patch. The empty discussion was never asked for. | false |
| Whole | Every page | true |
| A file with a gap | Every page that there is | false |
| A discussion with a gap | Every page that there is | false |
| No changed file, a whole discussion without a comment | The empty page of the discussion | true |

What was captured never changes. What was delivered is kept beside it, for each review alone, and the summary is worked out from the two whenever it is asked for. There is no stored answer that could go stale. A page counts as delivered when its result was built, found within the limit of a result and handed to the protocol layer for a caller that still waits, by a server that was not told to stop. A call that failed, was given up or made too large a result delivers nothing, and the same holds for a new review: it is held only when its result was handed over. The summary in a result counts the page of that result. Reading a page again changes nothing. The guarantee ends at the handover: whether the client received, kept or understood the page is outside it.

`coverage_complete` is a fact about reading. It is not a permission. The [policy](#what-the-policy-answers) asks for it among its own conditions.

Capture refuses to start a review when a full, immutable revision identity or a consistent comparison cannot be established. An abbreviated revision is acceptable only as input to an unambiguous resolution. A change that moves during capture is refused. Capture compares the inventory of changed files against the patch evidence it obtained and reports every detected omission explicitly.

The first release handles a proposed change whose source and destination are the same configured repository. A source in another repository is refused at capture with a typed reason.

### Capture on Bitbucket Cloud

A capture is four steps: the pull request is inspected, its comparison is read, its discussion is read, and the pull request is inspected again. It stands only when both inspections give the same pin. The title, the description, the author and the verdict of the bound account are those of the second inspection. A second inspection that fails keeps its own reason, so a pull request that was merged meanwhile is reported as not open and not as moved. A capture that failed or moved gives nothing, also when its comparison was read whole.

**The pin.** A pull request names its two commits by abbreviations. Each becomes a full identity in two independent ways, and both have to agree.

1. `GET commit/ABBREVIATION` has to answer with a commit of the bound repository whose 40-character hash begins with the abbreviation. A revision that the pull request gives in all 40 characters is taken as it is, without this request. The second step applies to it all the same.
2. One request lists the two branches that the pull request names. The answer has to hold each of them exactly once, of the bound repository, and each has to end at the commit from the first step. The page has to be the first and the only one by all that it says of itself: no page before or after it, and no more branches in all than it holds.

That the forge found one commit for an abbreviation is its word alone. The branch is the second witness. Both are read anew on each inspection. The pin holds the two full identities, the two branch names exactly as given, and the comparison semantics. A branch name is data: it appears in one request, as an escaped literal inside one encoded parameter, and never in a path. The effective base is not recorded in this release, and reading the comparison of a pin again is not claimed to select the same merge base.

**The author and the verdict.** Two facts decide later whether the owner may publish on a change, and neither is guessed. The change is the owner's own when the UUID of its author is that of the bound account. Where the answer gives no author, or one without a UUID, authorship is unknown: `own_change` is null, and the change can be read. A name proves nothing. The verdict of the bound account is read from the `participants` of the pull request. The list has to be there. Every entry of it needs a UUID that no other entry has, `approved`, and `state`, and the two have to agree: `null` with `false`, `approved` with `true`, `changes_requested` with `false`. Anything else refuses the capture as malformed. An account that a sound list does not name has given no verdict. The verdicts and identities of other accounts are not kept and not handed out.

**The comparison.** The list of changed files and the raw diff are asked for by the two full revisions, the source first, with `topic=true`. The list is the measure. One page of it is read, and a list with a further page is refused, whatever the link to that page says. The diff is read by its own counts and never by the look of a line: inside a hunk exactly the lines that its header counts are taken, so the content of a file cannot end a hunk or begin a section. Each section is tied to a listed file by the whole of its first line, which is built from the listed paths. No line is split to find a name in it.

**The discussion.** One request asks for the first 100 comments of the pull request, by the bound repository UUID. No link to a further page is followed, whatever it says. The answer has to be a first page in the documented form. Where it says that there are more comments, by a link to a next page or by a count above what it holds, the discussion is captured in part and says so. A page of exactly 100 comments that names no more is taken as the whole discussion.

A comment has a positive number, and one that answers another names it. Two comments with one number, a comment that answers itself through others, or a comment of another pull request refuse the capture. The text of a comment is its raw text. The text of a deleted comment is never kept. A pending comment is kept and marked. An author or a time that is missing is unknown, and nothing is put in its place. The place of an inline comment is kept as data: a path and line numbers that address nothing yet.

Threads are built before anything is cut or paged. A comment whose parent is not in the answer begins a fragment with its own answers, and the discussion is captured in part. A thread is resolved or unresolved by its first comment. For a fragment that is unknown, since its first comment is not there.

**Addressing.** The pull request and a commit are asked for by the configured name, and their answers say which repository they are of. The branches, the list, the diff and the comments say nothing of their repository, so they are asked for by the workspace and the bound repository UUID. No redirect is followed.

**Gap or refusal.** What is missing or not read is a gap of its file. The capture stands, and the file cannot be approved. What contradicts leaves nothing to stand on, and the capture is refused.

| Observed | Outcome |
| --- | --- |
| A listed file without a patch. A patch cut short by the end of the diff or by the next section, in a hunk or among the lines before it. Binary content. A stored large file or an attribute that is not known. A nested repository, by the list or by the mode in its patch. A path that git writes in quotes. A patch that is not UTF-8. A copy, which the list has as a new file. | A gap of that file, by its kind. |
| A whole patch whose counts, status, rename or labels differ from the list. What a patch that was cut short shows against the list: more lines than the list counts, another status, rename or label. Lines that the list counts for a file whose patch says that there is no content to show. A patch for a file that is not listed, also one of which only the beginning arrived, whatever else is missing. Two patches for one file: two sections that make the same file. A section that is tied to a listed file makes that file. A section with a path in quotes that is not read makes the second path of its first line, as written. The text of a plain first line is not asked which file it made, since a name may hold ` b/` itself. A section that contradicts itself, also one with a path in quotes. A copy that the list does not have as a new file, also one that it has as renamed, and also one with a path in quotes. More copies to a path in quotes than the list has new files with such a path. Changes between two equal revisions. | Refused as inconsistent. |
| Two listed files that the same first line would fit. | Refused as ambiguous. |
| Text that is not the grammar of a diff: lines beyond a hunk's counts, hunks out of order, a hunk that reads a line of a file that is not there or goes on past the last line of a side, a misplaced end-of-file marker, a similarity above 100%, a first line with a quote that is no path in quotes, anything before the first section or after the last. A part of a line at the end that can neither go on with its section nor begin another. | Refused as malformed. |
| A list that is not in the documented form, not the first page or not the only page. Lines removed from a new file or added to one that is gone. An attribute that is no word. A page of branches that is not the whole list by what it says of itself. | Refused as malformed, or as having several pages. |
| A revision that does not resolve, or that its branch does not confirm. | Refused as unresolved. |
| More comments than the one page that is read. A comment whose parent is not in that page. A comment text longer than is kept. | A gap of the discussion, by its kind. The patches stay readable, and coverage is never complete. |
| A page of comments that is not in the documented form, not the first page, or holds more than it asked for. A comment without a number or without its text, with a number twice, in a circle of answers, or of another pull request. | Refused as malformed. |

A patch that was cut short excuses what it lacks and nothing of what it shows. Fewer lines than the list counts are part of the gap. More lines, another name or another status are a contradiction, since nothing that is missing could take them back. The same holds among the lines before the content: a rename line without its partner at the end of a section is a cut, and one that another line follows is malformed. An empty list with an empty diff is a complete comparison of no files.

A section without a hunk is whole only where it says itself that there is no content to show: a change of the mode alone, a rename with a similarity of 100%, and a file created or deleted whose `index` line names the content of an empty file. Any other section that shows no content was cut short before it and is a gap: a creation or deletion without that line, a rename without its similarity. A dissimilarity is the opposite of a similarity and is never taken for one. What these lines say holds also where content follows them: lines that the list counts, or that the patch shows, on a side that the `index` line names as empty, or after a rename with a similarity of 100%, are a contradiction. A patch shows a line of a side wherever a hunk says that the side has one: a changed line, a line that both sides have, or the line that a range of no lines follows. Only the range `0,0` leaves a side without a line. A part of a hunk header at the end of the diff says the same where every header that begins with it gives the side a line. Content that only begins is content too. After lines that say that there is no content to show, which a copy with a similarity of 100% and no `index` line says as a rename does, or that neither side has any, a label, a note of binary content, the first sign of a hunk or a part of the first of them is a contradiction, since a hunk has a line on one side at the least. A section says this against itself, so it is asked of every section, whoever owns it.

The diff may end in a part of a line. Where some line that the last section may have next begins with that part, that section is cut short. A part that no such line begins with is malformed, by its form or by what the section said before: other text after the first signs of a hunk header, numbers that no hunk in that place begins with, a line that the section already has. For the header of a hunk the rule is exact. A whole header and a part of one are held to one check of the four numbers, and a part is taken where some header that would be accepted there begins with it, and nowhere else. Where the part can only begin a further section, a listed file that has no section yet has to be able to own it. A file whose section may be in quotes counts as without one only while there are more such files than sections in quotes, and a new file among them only while there are more new ones than copies among those sections. Otherwise the part is a patch for a file that is not listed.

**Limits.** A JSON answer may be 1 MiB and the diff 8 MiB. A larger one is refused. Paths are valid UTF-8 of at most 4096 bytes without an empty, `.` or `..` segment. They are the forge's text and are never opened on this machine.

**Errors.** A refusal has one of a fixed set of reasons with a fixed text. It carries nothing that the forge sent: no body, header, address or decoding message. A caller that gave up gets the error of its context and no capture, whatever cause it gave for giving up.

All of this is tested against answers in the documented form with diffs that a local `git` wrote. Capture refuses detectable conflicts between the pull request, the resolved commits, the branch tips, the list of changed files and the patches. Its interpretation of the resulting comparison depends on the documented, unverified provider assumptions. Agreement between these answers cannot independently establish equivalence to the comparison that Bitbucket displays. The assumptions, and which of them capture cannot notice to be wrong, are listed in the [provider evidence](RESEARCH.md#what-capture-assumes).

## Policy

One private, strict JSON file. No policy language.

```json
{
  "account": {
    "provider": "bitbucket-cloud",
    "actor_id": "{owner-uuid}",
    "credential": "keychain"
  },
  "repositories": {
    "trial": {
      "repository": "workspace/disposable-repo",
      "repository_id": "{repository-uuid}",
      "mode": "dry-run",
      "allow": ["comment", "approve", "request_changes"],
      "disclosure": true
    }
  }
}
```

| Rule | Decision |
| --- | --- |
| Unconfigured repository | Denied, including reads. |
| Newly configured repository | `dry-run`. Live mode needs an explicit local change of the configuration. |
| Identities | An identity is recorded only for the configuration it was verified for, and never replaced. A binding starts in `dry-run`: a repository in live mode without a bound account and an identity of its own makes the configuration invalid. |
| Actions | Explicit permissions per repository. Every effect of a plan must be permitted. |
| The owner's own change | Readable. All publication is refused. |
| Existing personal verdict | Never replaced implicitly. Changing it needs an explicit withdrawal first. |
| Approval | Needs complete required coverage and a written summary. |
| Request for changes | Needs a written reason. Partial coverage is disclosed. |
| Decline | Disabled by default. Needs a separate explicit grant, complete coverage and a written reason. Treated as irreversible. |
| Merge | Absent from the implementation, the permissions and the transport. |
| Rate | One publication at a time per change. At most ten comments per plan, the summary included. Bounded reads. Provider cooldowns are respected. No automatic retry of a write. |
| Policy change | Invalidates outstanding previews. A dry-run preview can never become a live submission. |
| Invalid configuration | Fails closed with a diagnostic the owner can act on. |

There is no override that lets an approval through on partial coverage.

The MCP client's own permission prompt is an optional interaction that the owner controls. The gateway enforces its policy even when the client permits every tool call automatically.

### What the policy answers

One evaluation decides whether a draft may be submitted. `show_draft` makes it, and `submit_review` makes it again. A refusal is no failure of `show_draft`: the preview is shown whole, with every reason that applies, each once and in this order, and without a `plan_id`.

| Reason | When |
| --- | --- |
| `nothing_to_submit` | The draft has no effect. The other reasons are not looked for. |
| `author_unknown` | The forge did not say by an identity who wrote the change. |
| `own_change` | The bound account wrote it. |
| `comment_not_permitted` | There is a comment or a summary, and `comment` is not granted. |
| `approve_not_permitted` | There is an approval, and `approve` is not granted. |
| `already_approved` | There is an approval, and the account has approved already. |
| `withdrawal_required` | There is an approval, and the account has asked for changes. |
| `summary_required` | There is an approval without a summary. |
| `incomplete_coverage` | There is an approval, and `coverage_complete` is false. |
| `discussion_too_long` | There is an approval, and the captured comments and those of the draft, the summary included, are more than the 100 that the forge gives whole. Answers and deleted comments count. The discussion could not be checked before the approval. |

An existing verdict and incomplete coverage do not stand against a draft that keeps the verdict. The preview shows both. A repository that grants `approve` and not `comment` permits no approval, since an approval needs a summary. `open_review` returns the configured grants as `allowed`: a grant alone does not say that this release can carry the action out.

### Disclosure and summary

Disclosure is on by default and configurable per repository. The gateway renders this footer itself and shows it in the preview:

> Reviewed with an AI agent on behalf of the account owner.

An approval, a request for changes and a decline need a visible summary. On Bitbucket Cloud the summary is a general comment published before the decision, so a summary plus an approval is exactly two remote writes. A withdrawal can stand alone. The provider's native verdict carries the owner's identity either way.

## Publication

`show_draft` asks the adapter to plan the draft. The core verifies that the plan represents exactly the requested effects, validates every effect against policy and returns the rendered preview with its `plan_id`. The `plan_id` is a deterministic digest of the actor, provider, repository, proposed change, complete pin, expected personal verdict, rendered effects and their order, mode and effective policy. Replacing the draft invalidates its outstanding preview. An agent cannot preview one text and submit another under the same identifier.

`submit_review` then follows this protocol.

1. Take a local cross-process lock for the account, repository and proposed change.
2. Check the journal for an earlier submission of this plan and for an unresolved operation. On a replay return the recorded result. While an earlier outcome is uncertain, publish nothing.
3. Reload the policy. Verify the preview binding, the authenticated identity, the repository identity, the open state, the author, the expected personal verdict and the complete pin: the source and destination revisions, the target branch, the comparison semantics and the effective comparison base when it is available. Refuse stale input before sending anything.
4. For an approval, verify coverage and refresh the discussion. If material discussion changed since capture, require a fresh review. The confirmed comments of this same submission, such as its summary, are not such a change: later checks tell them apart from what others wrote meanwhile.
5. In dry-run mode, record the simulation and return without entering the write transport.
6. For every planned step: recheck the change immediately before the write, durably record the intent, send once, durably record the outcome and the remote identifiers. Stop on failure or uncertainty.
7. Publish comments before the verdict. Revalidate immediately before the verdict.
8. Read back the resulting state and comparison. Report confirmed publication, partial publication, uncertainty or a detected race as it is.

The journal records one of four outcomes for each step.

| Outcome | Meaning |
| --- | --- |
| `confirmed` | The provider confirmed the effect. |
| `rejected` | The provider definitely refused the operation. |
| `unknown` | The operation may have succeeded: the gateway cannot establish whether the request was sent or accepted. This includes a crash after the durable intent and before a durable result. |
| `not_attempted` | No request was sent for this step. |

A timeout after sending a comment is `unknown`. That write is never retried automatically, and a repeated submission does not send it again. The owner inspects the forge and records the outcome with `hardline reconcile`. An operation whose outcome still cannot be established stays unresolved. A fresh review can then finish the remaining work.

Hardline never withdraws a verdict on its own after it detects a race. A compensating request could remove something the owner did meanwhile through another client, and it cannot undo a merge. A detected race or a failed verification is prominent in the result and in the journal, with the observed revisions, the confirmed effects and the recovery action to take.

The private journal records the plan identifier, actor, repository and change identities, reviewed pin, coverage at submission, mode, planned effects and rendered text, step outcomes, remote identifiers and verification result. It never stores the credential or copies of the captured patches and source files. Published text may itself contain quoted source code.

### What is implemented now of a submission

**The draft.** `set_draft` takes the whole draft: at most ten comments, the summary included, each at most 4096 bytes before the footer, valid text without a NUL and with at least one character that shows: a letter, a digit, a sign or a symbol. Space, control and formatting characters show nothing. What Markdown makes of a text is not looked at. The texts are kept as they are. Every successful call voids the preview, also where the draft is the same. A refused call changes neither. A draft whose preview would not fit one answer beside the widest coverage is refused at once, and nothing is ever cut. A review begins with the empty draft, and `open_review` is refused where that has no room, so every open review can be shown. Measured for plain letters, about 20 KB of text fit in all, and less where JSON escapes them.

**The rendering.** With disclosure on, an empty line and the footer follow every text that is published, also where the text says something like it already. The preview, the plan and its identifier are made from the same rendered texts.

**The plan.** The adapter turns the draft into steps and asks nobody: the comments in their order, the summary, the approval. The core has made the steps that the draft asks for before that, compares the two by kind, place, text and order, and goes on with its own. Anything else makes no preview. The `plan_id` is `plan_` and the SHA-256, in hexadecimal digits, of the following, in this order. Each text is preceded by its length in bytes, and each length and each number is eight bytes, the highest first.

1. The text `hardline plan 1`, the provider, the identity of the account.
2. The pin: name and identity of the repository, the change, source, destination, source branch, target branch, semantics, base. An unknown base is an empty text.
3. The verdict that the account is expected to have, and the mode.
4. The number of grants, and the grants in alphabetical order. The disclosure, `on` or `off`.
5. The number of steps, and of each its kind, the name and the identity of the repository, the change, and the text.

Handles, coverage, names, the title, the description and times are not in it, so the same plan has the same identifier in every process. The identifier names a plan. That this review previewed it is known to the review: `submit_review` takes only the plan of the last preview that was handed over.

**One call at a time.** `set_draft`, `show_draft` and `submit_review` have the draft of a review one at a time, until their result is handed over. A second call meanwhile is refused and changes nothing. The pages can be read all the while. What a call would change of its review, a draft, a preview or the end by a simulation, is changed when its result is handed over, as the delivery of a page is. A publication closes its review whether or not anybody hears of it.

**The submission.** Without something that publishes, a repository in live mode is refused before anything is read. Otherwise the checks are made in this order, and the first that fails ends the call and records nothing.

1. A review that was submitted gives the same submission for the same plan again, and refuses every other plan.
2. The `plan_id` is that of the current preview.
3. The journal of the change is free, and is taken until the submission ends. A plan that was published before, or may have been, by whatever review and process, gives back that submission with its own `submission_id` and `replayed`. The review is closed with it. Nothing else is checked, read or sent.
4. No step of an earlier submission for the change is unresolved. This stops a simulation as well.
5. The configuration, read anew from where the server was started with, stands in the same place and says the same of the provider, the store of the credential, the account and this repository: alias, name, identity, mode, grants and disclosure. The order of the grants and the other repositories do not matter.
6. The pull request, read once, is open and has the same pin, the same author and the same verdict of the account.
7. The policy still permits the plan, with the coverage by now.
8. For an approval, the discussion, read once, is whole and says what the captured one said: the same comments by their identity, parent, author, text, place, deletion, pending state and the resolution of their thread. Names, times and the order do not matter.

In dry-run the simulation is recorded then, and every step comes back as `simulated`. This is no outcome of a write, and no remote identifier is made up. From then on the review is closed: another plan and another draft are refused, `show_draft` shows what was submitted, and the pages stay readable. A simulation stands in the way of no later submission.

**The publication.** For each step, in the order of the plan:

1. For an approval, the discussion is read again. It has to be whole, and what the captured one said. A forge may show a comment a moment after it has confirmed it. So where a comment of this submission is not there yet, and that is all that is wrong, the discussion is read again after a second: three times in all, and once in a submission. All of these readings, the first included, have three seconds together, and where none is answered in that time the discussion counts as not read. A discussion that says anything else, that has a gap, that could not be read or that has lost a comment again is not read another time. When the time is over, what is missing is missing, and the approval is not sent. The comments that this submission has published are taken out of it, each by its identity: each has to be there once, at the first place of a thread of its own, by the account, on no line, not deleted, not pending and with the text that was sent. An answer to one of them is something new, and so is any other comment.
2. The pull request is read again. It has to be open, with the same pin, author and verdict.
3. The intent is recorded and made to last. The first one goes to the journal together with the plan, in one piece, so that a failure before it means that nothing was sent and the review can still be submitted.
4. The step is sent, once. A caller that gave up before this moment sends nothing more. One that gives up later does not end what was sent: the call runs to its result, and that is recorded. Whether the caller still gets this answer is up to the protocol, which drops the answer to a cancelled request. The same plan gives it again.
5. The outcome is recorded. `confirmed` needs a receipt that says that the step took effect, with an identity for a comment that no other comment of the journal has, and without one for a verdict. `rejected` needs a receipt that says that it definitely did not. Any error and any other receipt is `unknown`.

What does not hold, a step that is not confirmed and a journal that fails end the submission, and nothing more is sent.

**The two writes of Bitbucket Cloud.** What publishes is made with the credential that was shown to be of the account, for the one repository, when a repository in live mode is submitted. It refuses a step on another change than that of the pin, on another repository, of another kind, a comment without a text and an approval with one. A comment and a summary are the same request.

| Step | Request | Took effect | Definitely refused |
| --- | --- | --- | --- |
| A comment, a summary | `POST pullrequests/{id}/comments` with `{"content":{"raw":TEXT}}`, the text of the preview word for word | `201` with a general comment by the account, not pending and not deleted, on this pull request where it names one, with exactly that text | `403`, `404` |
| An approval | `POST pullrequests/{id}/approve` without a body | `200` with the account as a participant, `approved` and in the state `approved`, in an answer that does not say that it is something else | `401`, `404` |

Every other answer, and none, leaves the step `unknown`: another status, also one of success, an answer that does not show what was asked for, a text that comes back changed, a time limit, and a connection that fails at whatever moment. The refusals are those that the API description documents for that request and no others, so a `403` to an approval is `unknown`. To say wrongly that a write was refused would let the next plan publish it twice.

The last check before a request leaves knows these two forms and nothing else: the method, the address, the names in the header, and the body, which for a comment is the one member with the text. What it has checked is what is sent.

A request is sent once. It has a connection of its own, and nothing by which the HTTP library could send it again: no way to get its body a second time, no idempotency key, no redirect.

**The verification.** After a submission that sent something the pull request, the comparison and the comments are read once more, and for a plan with an approval the whole discussion, unless the caller has given up. Where the submission has not waited yet for a comment to be shown, this look does, in the same way. The result is `verified`, `changed` or `unverified`, with the subjects that differ, those that were not seen, and the revisions and the verdict each time that they were observed to be otherwise. The subjects are `state`, `revisions`, `author`, `verdict`, `comparison`, `comments` for those of this submission, `discussion` for what others say, and `outcomes`. What was found to differ once stays in the result with what was observed then, also where a later look does not show it. `discussion` is looked at only for a plan with an approval. An unknown step makes it `unverified` at best. The verification changes no outcome.

**The result.** Besides the outcomes, a submission has one result and one reason why it stopped. Both follow from the records.

| Result | Meaning |
| --- | --- |
| `simulated` | A dry-run. |
| `published` | Every step took effect. The verification may still say `changed`. |
| `partial` | Some steps took effect, and it is known of all others that they did not. |
| `uncertain` | A step is unknown, and the owner has not established what became of it. |
| `rejected` | Nothing took effect: the provider refused the first step. |
| `not_published` | Nothing took effect: the owner established it. |
| `not_attempted` | Nothing was sent. |

### The journal

**The place.** `hardline/journal` in the configuration directory of the user, whatever `--config` says. Two configurations of one user, two names for one repository and any number of MCP clients share it. There is one file for each account, repository and change, named by a digest of these, and nothing falls back to another place. The guarantee holds for the processes that share this directory on a local file system. Another user, another machine or a changed `HOME` or `XDG_CONFIG_HOME` has a journal of its own and does not know of this one.

**Private.** The directory and the files belong to the user and are open to nobody else. A link, another kind of file, a second name of a file, another owner and a wider mode are refused, on what was opened. So is an access control list on macOS. On Linux a list that gives anybody else anything shows in the mode, and is refused by that. Hardline repairs none of them. The directories above may be links and are not checked.

**What is in it.** One JSON object on each line: the submission with its plan and first intent, an intent or an outcome for a step, the end with its verification, and a finding of the owner. A submission holds the identifiers, the account, the pin, the mode, the grants, the names of the branches, the author, the coverage as numbers, and the texts as they were, or would be, published. That is so for a simulation too: **the texts of a dry-run are kept after the process has ended.** There is no patch, no comment of others, no handle of a review and no token.

**Lasting.** An intent and an outcome count once the system reports them as synchronized, and so do the directories when a journal is made or found. Where it cannot be established that a directory was, nothing is sent. On macOS this asks the drive to write through, and is an ordinary `fsync` on a volume that does not support that. It is as good as the storage keeps what it says it has written, and has not been tested with a power failure. After a write that fails nothing more is written or sent by that submission, since the file may hold any part of it.

**Reading.** Every reader takes the whole file through the same rules, which know the order of the records, the form of every member and the digest of the plan. Of a plan it checks what a record can show:

* Some configuration can have the provider, the account, the repository, the mode and the grants.
* Nothing in the policy stands against the steps, with the author, the earlier verdict and the coverage of the record.
* The texts keep the rules of a draft, and the preview of the plan fits an answer.
* The numbers of the coverage agree with each other. They keep to the 200 files and the 1000 pages of the discussion, and the answer that opened the review has room for that many files with everything else at its least: paths of one byte, the shortest gap that a file with or without a patch can have, no title and no description.

A record does not show the paths, the titles, the patches and the discussion of a review, and the journal does not know the forms that belong to the provider, such as those of a change or a revision. So it does not say that a review like this was open. The number of the captured comments is not in a record either, and `discussion_too_long` is not checked there.

An end has to be one that a publication can have: there are two looks at the change at most, the one that ended the submission and the last one, and the reason to stop, the subjects and the observed states have to come from them. The one thing that is dropped is a last line without its end, which a process leaves that ended in the middle of a write. Anything else that does not fit makes the journal damaged: nothing is submitted for that change, and nothing is repaired.

**One at a time.** A submission has its journal alone from its first look to its end, `reconcile` has it while the owner decides, and `log` shares it with other readers while it reads. Nobody waits: whoever comes meanwhile is told that it is in use.

**Room.** A journal takes 16 MiB. Before the first intent there has to be room for everything that the submission can still record, and room is kept for the findings of the owner.

**Removing it.** Hardline never deletes a journal. The owner may, and what goes with it is the knowledge of what was published: the same plan can then be published twice, and an unresolved step no longer stops anything.

### Recovery

`hardline log` shows every submission, and for a step that is unresolved two commands. The owner looks at the pull request at the forge and runs the one that says what they found:

```sh
# It took effect:
hardline reconcile SUBMISSION --step N --outcome published
# You established that it did not:
hardline reconcile SUBMISSION --step N --outcome not-published
```

The command reads every journal first, and records nothing where one cannot be read or two have the submission. It shows the account, the repository, the change, its revisions, the step and its text, and takes a typed `yes` at a terminal and nothing else. It asks the forge nothing. The outcome stays `unknown` in the history, with the finding beside it, and a finding is recorded once.

That a comment or an approval is not to be seen is no proof that it was not published. A request without an answer may still take effect, a comment may have been deleted and an approval withdrawn since. Where it cannot be established the step is left as it is, and nothing is submitted for the change.

What comes after a submission depends on its result.

| Result | The same plan again | What to do |
| --- | --- | --- |
| `published`, `partial` | Gives back this submission | For the rest, a fresh review with a draft of only that. An approval needs a summary of its own there. |
| `uncertain` | Gives back this submission | `reconcile`. Every other plan for the change is refused until then. |
| `rejected`, `not_attempted`, `not_published` | Is submitted, from a fresh review | A fresh review. |

A repeated plan is recognized as a whole. Hardline does not look for a single comment that was published before in another plan.

### The guarantee

> Hardline checks that the proposed change still matches the reviewed revisions before publishing. On Bitbucket Cloud, a change can still move between a check and a write. Comments and verdicts are separate operations and may succeed independently. Hardline reports detected races and uncertain outcomes. It cannot guarantee that a Cloud approval applies exclusively to the revision reviewed.

## Credential and egress

* The credential is the owner's personal API token. It is stored in the macOS Keychain by default. An environment-variable backend, selected explicitly, serves development and other operating systems. The token never appears in the configuration, command arguments, review state, tool output or logs.
* The token is sent as a Bearer token, so no email address is kept. The Keychain item belongs to one configuration file: its name carries a digest of the file's resolved location, in the spelling that the volume stores, and two configurations never share a token. A command works at the location it loaded the configuration from: it refuses to store or write when the path leads elsewhere by then. The stored value begins with a fixed word, and a value without it is refused. Only the store that the configuration selects is consulted.
* The authenticated account and each configured repository are bound by their stable remote identities. The bindings are resolved during setup and verified before publication. The configured identity governs reads as well: a renamed or reassigned `workspace/repository` name never causes another repository's code to be delivered to an agent.
* The transport has a fixed HTTPS origin and typed request paths. It validates the method, destination, repository and the operation's body. It uses no proxy, whatever the environment says.
* A write never follows a redirect. Capture follows neither a redirect nor a pagination link: every request goes to an address that Hardline built itself. Where a later read follows one, it is validated against the same origin, the same repository and the permitted endpoint shapes before a new request goes out.
* A client is made for one configured repository. It sends no request but a GET without a body. It can ask for the pull requests, commits, branches and comparisons of that repository, and for the first page of the comments of one of its pull requests, and for nothing of another repository.
* What publishes is another client with a check of its own, made for one repository in live mode. It sends two requests, both by the identity of the repository and without a query: a comment on a pull request and its approval. There is no way in the program to send a merge, a decline, a request for changes, a deletion or an edit.
* Provider URLs, paths, descriptions, source code and comments are untrusted input.
* Diagnostic output is redacted.

The token for Bitbucket Cloud needs four scopes. A verdict needs the two pull request scopes together. That pair also permits merging, creating and updating pull requests, which the transport cannot send.

| Scope | Purpose |
| --- | --- |
| `read:user:bitbucket` | Verify the authenticated account. |
| `read:repository:bitbucket` | Resolve revisions and read repository-level comparison resources. |
| `read:pullrequest:bitbucket` | Read the proposed change and its discussion, and publish comments. |
| `write:pullrequest:bitbucket` | Together with the read scope above: approve, request changes, decline and withdraw. |

## Skill and profile

The portable `hardline-review` skill defines the review procedure. The owner's private `REVIEWER.md` defines blocking defects, nonblocking findings, matters to ignore, evidence required for approval, and the tone and explanation of verdicts. The repository ships a short example profile. The owner's personal profile stays outside the repository. Several clients can use different profiles with the same gateway.

## Limits of the trust boundary

* **Same user.** An agent with unrestricted shell access under the owner's account may be able to read the credential, alter the policy or bypass Hardline. The first release provides controlled delegation through the gateway. Strong isolation is a separate deployment problem.
* **Instructions inside a change.** The skill treats everything a repository or a pull request supplies as review material. A pull request cannot select a profile, grant authority or change the workflow. The gateway's policy holds whatever the agent was told.
* **Where the source goes.** A local gateway does not by itself keep reviewed source local. The connected agent's model and its data-handling terms decide that.

## The forge boundary

```go
type Forge interface {
    Viewer(ctx context.Context) (ActorID, error)

    Inspect(ctx context.Context,
        change ChangeRef) (State, error)

    Compare(ctx context.Context,
        pin Pin) (Comparison, error)

    Threads(ctx context.Context,
        change ChangeRef) (ThreadSet, error)

    File(ctx context.Context,
        source Source, lines LineRange) (FileSlice, error)

    Plan(state State, draft Draft) ([]Step, error)

    Send(ctx context.Context,
        pin Pin, step Step) (Receipt, error)
}

// Optional discovery capability.
type QueueSource interface {
    Assigned(ctx context.Context,
        repo RepoID, cursor Cursor) (Page[ChangeSummary], error)
}
```

| Type | Meaning |
| --- | --- |
| `ChangeRef` | The configured repository identity and the provider's own identifier of the change. |
| `State` | Remote state, author, the actor's current verdict, capabilities and the pin. |
| `Pin` | Stable repository and revision identities, target branch, comparison semantics and the effective comparison base when known. |
| `Comparison` | File inventory, patches, valid anchors and coverage. |
| `ThreadSet` | Discussions, reply targets, resolution state and coverage. |
| `Source` | A repository and an immutable revision selected by the gateway, plus a validated path. |
| `Draft` | Semantic comments, summary and decision. |
| `Step` | One typed publication operation. It may hold several effects that the provider supports together. |
| `Receipt` | Confirmed effects, remote identifiers, observed state and the outcome class. |

* `Compare` and `Threads` own the provider's pagination. The core receives explicit coverage and pages the captured content to the agent on its own terms. In this release `Compare` reads a single page and refuses a longer list.
* The types are filled as the issues need them. `State` holds the pin, the author, what the change says of itself and the verdict of the one account that it is read for. `Comparison` holds the listed files with their patches and gaps. `Step` holds one effect: its kind, the change and the text. `Receipt` says that the step took effect, with the identity of a comment, or that it definitely did not; an adapter that cannot tell returns an error. The core asks for `Send` with an interface of its own, apart from what reads. `File` comes later.
* `Plan` does no network or filesystem I/O. It returns steps for all requested effects or refuses with a typed reason. `Send` executes exactly one step. Neither accepts an arbitrary HTTP request.
* The adapter implements `File` from the start and returns a typed unsupported-operation error until source context is implemented in issue 12. It implements the optional `QueueSource` interface when queue discovery is added in issue 13.
* The core deals in repositories, proposed changes, revisions and patches. It has no Git-specific revision algorithm, and the first release needs no local checkout. An adapter may use one internally later.

Capabilities describe what an operation guarantees. Three properties are independent:

* associating a review with a revision,
* rejecting a write unless a revision still matches,
* publishing several effects in one operation.

Accepting a commit identifier does not by itself make a write conditional on it.

| Property | Bitbucket Cloud | A provider with native review submission |
| --- | --- | --- |
| Capture | Resolve immutable revision identities and obtain the provider's effective comparison. | Resolve the provider's own comparison and revision identities. |
| Planning | One step per comment, then one verdict step. | Combine eligible effects into one native review step. |
| Revision binding | Client-side checks, with an unavoidable race. | Pass the reviewed revision where supported. Advertise enforced matching only when it is established. |
| Failure | Earlier comments may stay visible after a later failure. | Report the actual outcome of the native operation and of any separate effects. |
| Unsupported operation | Typed refusal before publication. | The same. |

No second adapter is built or simulated now. The guarantees of another provider are established when its adapter is commissioned. See the [provider evidence](RESEARCH.md#other-providers).

### Testing the seam

* **Core scenario tests** use a recording fake `Forge` to establish policy, sequencing, stale-input handling and recovery.
* **Adapter contract tests** run the real adapter against sanitized recorded HTTP fixtures: pagination, redirects, short revisions and publication responses.

A fake that implements the interface cannot prove that a real adapter obeys it. The shared contract suite grows from the behaviour of the real adapter. It is a test package, not a framework.

## Extending

**Add a forge.** Implement the adapter and its restricted transport, wire it into configuration and startup, and pass the shared contract tests on sanitized recordings of the provider's responses. Reuse the existing core, tools and skill wherever the provider's actual guarantees fit the contract. Revisit the boundary only when integration evidence requires it.

**Add a review operation.** Define it as a typed part of the draft. Give it a permission name in the policy. Teach `Plan` to turn it into a `Step` and `Send` to return its receipt, so that the preview and the journal show it. An adapter that cannot do it refuses with a typed reason. The list of tools does not grow.

There is no plugin loader, provider registry or workflow engine.

## Not in this design

Merging. Creating or editing pull requests. Pipelines. Changes from forks. Webhooks and polling daemons. A multi-user service. Bitbucket Data Center or any second provider. A local mirror or checkout. Model calls inside the gateway.
