# Hardline Gateway

**Code review on your behalf.**

Hardline lets a local agent review a proposed change and act on your behalf, within rules you set, while keeping a record of what it reviewed and what it published.

The repository is `hardline-gateway`. The product is called Hardline for short, and its command is `hardline`.

**Status** · Early development. The executable keeps the private configuration, stores your Bitbucket API token, binds your account and your repositories to their identities on Bitbucket Cloud and checks all of that. An agent can open a pull request through it, read what was captured, draft general comments with a summary and an approval, preview exactly what would be published, and submit that. In dry-run a submission is simulated and recorded in a private journal. In live mode, which you enable for a repository yourself, the comments and the approval are published under your account. All requests to Bitbucket, those that read and those that publish, are tested against a local stand-in and **have not been tried with a real token yet**. Try it on a repository that you can lose first. The [roadmap](docs/ROADMAP.md) lists the work, Bitbucket Cloud first.

## What it is

You are a reviewer on pull requests. You have local agents, such as Claude Code or Codex, that know how you review. Hardline is the line between them and your forge: one local program that an agent reaches over MCP and that speaks to the forge under your account.

It is not one more MCP wrapper over a forge API. The unit is a **review**: one proposed change at the revisions that were read, a draft of comments and one decision, a preview, and one submission checked against your rules and written to a journal.

You determine the reviewing style, in a profile of your own. Hardline determines what an agent may publish and records what happened.

## How a review goes

1. You allow a repository in a private configuration file. It starts in dry-run.
2. Your agent opens a review of a pull request and reads the patches and the discussion through Hardline.
3. The agent drafts comments and a decision. Nothing is published.
4. The agent asks for a preview: the exact text, where it goes, in which order, and whether your rules permit it.
5. The agent submits the preview using its review and plan identifiers. It cannot add anything at this point.
6. In dry-run, Hardline records a simulation and changes nothing on the forge. To publish, you explicitly enable live mode for that repository and the agent starts a fresh review with a fresh preview.
7. On an authorized live submission, Hardline publishes the comments, then the verdict, and records the outcome of every step.

## What an agent can do in your name

The first release covers general and single-line inline comments, replies, approval, a request for changes, withdrawal of either verdict, and decline when you have explicitly enabled it. The MVP proves the core of it: one summary comment and one approval.

> Hardline checks that the proposed change still matches the reviewed revisions before publishing. On Bitbucket Cloud, a change can still move between a check and a write. Comments and verdicts are separate operations and may succeed independently. Hardline reports detected races and uncertain outcomes. It cannot guarantee that a Cloud approval applies exclusively to the revision reviewed.

## What it will not do

* Reach a repository you have not configured, even to read it.
* Publish in a repository that is still in dry-run.
* Approve a change that was not delivered to the agent in full.
* Publish something other than what was previewed.
* Retry a write or withdraw a verdict on its own.
* Merge. That operation does not exist in the program.
* Call a model. Judgment stays with your agent and your profile.

Published comments say that an AI agent reviewed on behalf of the account owner, unless you turn that off for a repository. The verdict itself carries your name either way: you are responsible for what is published under your account.

Hardline is not a sandbox. An agent with an unrestricted shell under your account may be able to read the credential or bypass the gateway. And a local gateway does not keep the reviewed source local: your agent's model and its terms decide that.

## Build it

Hardline needs Go 1.27 or later and runs on macOS and Linux.

```sh
go build ./cmd/hardline
./hardline init --repo trial=WORKSPACE/NAME --allow comment,approve
./hardline auth
./hardline doctor
```

On Linux there is no Keychain. After `init` and before the first `auth`, select the `env` store as described under [The token](#the-token).

`init` writes the private configuration to `hardline/config.json` in your user configuration directory, or to the path you give with `--config`. A repository it adds starts in dry-run with disclosure on. No command sets live mode: you enable it for a repository by editing the file.

A configuration that you name with `--config` needs the same `--config` on every command that takes it (`init`, `auth`, `doctor` and `mcp`), also on a command that a message tells you to run. The stored token belongs to the place of its configuration.

`auth` asks for your Bitbucket API token at a prompt that does not show it, or reads one line from standard input. The token is never an argument, and Hardline never writes it to the configuration or to its output. Before anything is stored, Bitbucket has to accept the token. Then `auth` stores it and records the identity of your account and of each repository that has none yet. A repository that cannot be read stays without an identity, and `auth` says so.

A later `auth` replaces the stored token and binds what is still unbound. It does not ask Bitbucket about a repository that is bound already, so it does not show that such a repository is still readable or still the same one. `doctor` does.

`doctor` checks the configuration, the token, the account and every repository, bound earlier or not. It reads only. It compares what Bitbucket says with the recorded identities, so it reports a token of another account and a name that now leads to another repository.

`hardline mcp` is the command an MCP client starts. It refuses to start on a configuration that is invalid or open to other users. It offers six tools. `open_review` captures a pull request of a configured repository, `read_patch` hands out the patch of one changed file page by page, and `list_threads` hands out the discussion. `set_draft` replaces the draft of a review, `show_draft` previews it with the policy's answer, and `submit_review` submits what was previewed. For a repository in dry-run that is a simulation, recorded in the journal. For one in live mode the comments, the summary and the approval are published, each once, the approval last and only when everything before it is confirmed. The result says what became of each step, and whether the pull request is still what was reviewed. The server goes by the configuration that it read when it started, and a submission is refused when the file says something else about the repository by then: after a change of the configuration, start the MCP server again and open a fresh review.

### The journal

Every submission is recorded in the directory `hardline/journal` of your user configuration directory, whatever `--config` says. That is `~/Library/Application Support/hardline/journal` on macOS and `~/.config/hardline/journal` on Linux, or below `XDG_CONFIG_HOME` where that is set. The files are readable for your user alone. They hold the plan with the texts of its comments, also those of a dry-run, what became of each step, and neither your token nor the patches. An MCP client that keeps its own transcript keeps these texts there as well.

`hardline log` shows what was submitted, the newest first, and `hardline log SUBMISSION` shows one with its texts. It reads the journal alone and needs no token.

Where the outcome of a step is not known, because the answer never came or the process ended, Hardline sends nothing again and submits nothing else for that pull request. Look at the pull request on Bitbucket, then run one of the two `hardline reconcile` commands that `log` shows, the one that says what you found. It asks you to confirm at the terminal and records what you found. That you do not see a comment is not enough to say that it was not published: it may still arrive, or may have been deleted. [Recovery](docs/SYSTEM-DESIGN.md#recovery) says more.

The journal is kept until you remove it. Without it Hardline does not know what it published, and the same plan can be published twice.

### The token

Create an API token with scopes in your Atlassian account, for Bitbucket, with `read:user:bitbucket`, `read:repository:bitbucket`, `read:pullrequest:bitbucket` and `write:pullrequest:bitbucket`. Hardline sends it to `https://api.bitbucket.org` and nowhere else, follows no redirect and uses no proxy, whatever the environment says.

On macOS the token is kept in the Keychain, one item for each configuration file. The item belongs to the location of the file, so a configuration that you move needs `hardline auth` again. Hardline reads only an item that it stored itself. Any program that runs under your account can ask the Keychain for the item, as it can read the configuration: Hardline controls what an agent does through it and is not a sandbox.

On Linux, or when you prefer it, write `"credential": "env"` in the configuration and give the token in the environment variable `HARDLINE_BITBUCKET_TOKEN`. With this store `auth` asks for nothing and stores nothing: it has Bitbucket verify the token that the variable holds and records the identities that are missing. Every command that contacts Bitbucket needs the variable. Hardline uses the one store that the configuration names and never falls back to the other.

### Identities and live mode

A binding always starts in dry-run. A repository in live mode needs an identity of its own and a bound account, and a configuration that says otherwise is refused as a whole. To bind another account or another repository, write `""` for the identity and `"dry-run"` for the mode, then run `hardline auth`.

## Documents

| Question | Document |
| --- | --- |
| What is it for, and what is the MVP? | [Product requirements](docs/PRD.md) |
| How does it work? | [System design](docs/SYSTEM-DESIGN.md) |
| What is built in which order? | [Roadmap](docs/ROADMAP.md) |
| What exists already, and what does Bitbucket Cloud allow? | [Prior art and provider evidence](docs/RESEARCH.md) |
| Why these decisions? | [ADR 0002](docs/adr/0002-personal-review-gateway.md), which supersedes [ADR 0001](docs/adr/0001-runtime-and-boundaries.md) |

## The name

In The Matrix, the hard line is the wired connection that the operator keeps open for the crew inside. Here it is the line between your agents and your forge.

## License

[Apache License 2.0](LICENSE)
