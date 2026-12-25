#!/bin/sh
# Makes the raw diffs of this directory with git itself, and the lists of
# changed files that belong to them in the form that Bitbucket documents.
#
#   sh make.sh OUTPUT-DIRECTORY
#
# The diffs are what `git diff` writes for two small repositories that this
# script builds in a temporary directory. They are not answers of Bitbucket:
# they show the forms of a diff, and the lists are built from git's own
# counts. The script needs git and python3 and a file system that takes a
# file name with a tabulator and with a backslash.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
out=$(cd "$1" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid
export GIT_AUTHOR_DATE=2026-01-01T00:00:00Z GIT_COMMITTER_DATE=2026-01-01T00:00:00Z

numbered() { i=1; while [ "$i" -le "$1" ]; do echo "line $i"; i=$((i + 1)); done; }

# write NAME: the diff of main...feature and its list of changed files.
write() {
	git diff --no-color -M main...feature > "$out/$1.diff"
	git diff --no-color -M --raw -z --numstat main...feature | python3 -I "$here/diffstat.py" > "$out/$1.diffstat.json"
	{ git rev-parse feature; git rev-parse main; } > "$out/$1.revisions"
}

# The first repository: every form that this release reads whole.
mkdir "$work/complete" && cd "$work/complete"
git init -q --object-format=sha1 -b main .
numbered 30 > modified.txt
printf 'gone one\ngone two\n' > removed.txt
numbered 8 > renamed-old.txt
numbered 5 > moved-old.txt
printf '#!/bin/sh\necho hi\n' > mode.sh
printf 'kept\nold end' > no-newline-both.txt
printf 'kept\nold end\n' > no-newline-new.txt
printf 'kept\nold end' > no-newline-old.txt
printf 'kept\nsame end' > no-newline-context.txt
printf 'crlf one\r\ncrlf two\r\n' > crlf.txt
printf 'x\n' > 'name with space.txt'
mkdir 'x b' && printf 'trap\n' > 'x b/y'
printf 'x\n' > 'trailing '
printf 'x\n' > ' leading'
printf 'header one\nheader two\nheader three\n' > looks.txt
ln -s modified.txt link
git add -A && git commit -q -m base
git checkout -q -b feature
{ echo 'line 1'; echo 'line two'; numbered 30 | tail -n 28 | sed 's/^line 25$/line twenty-five/'; echo 'line 31'; } > modified.txt
git rm -q removed.txt
git mv renamed-old.txt renamed-new.txt && sed -i.bak 's/^line 3$/line three/' renamed-new.txt && rm renamed-new.txt.bak
git mv moved-old.txt moved-new.txt
chmod +x mode.sh
printf 'kept\nnew end' > no-newline-both.txt
printf 'kept\nnew end' > no-newline-new.txt
printf 'kept\nnew end\n' > no-newline-old.txt
printf 'first\nkept\nsame end' > no-newline-context.txt
printf 'crlf one\r\ncrlf 2\r\n' > crlf.txt
printf 'x\ny\n' > 'name with space.txt'
printf 'trap\ndoor\n' > 'x b/y'
printf 'x\ny\n' > 'trailing '
printf 'x\ny\n' > ' leading'
printf -- 'header one\n-- a/looks.txt\n++ b/looks.txt\n@@ -1,3 +1,9 @@\ndiff --git a/evil b/evil\nheader two\nheader three\n' > looks.txt
rm link && ln -s crlf.txt link
: > empty-added.txt
printf 'new\nfile\n' > added.txt
git add -A && git commit -q -m change
write complete

# The second repository: what this release reports as a gap.
mkdir "$work/gaps" && cd "$work/gaps"
git init -q --object-format=sha1 -b main .
printf 'x\n' > plain.txt
printf '\000\001\002binary\000' > image.bin
: > empty-removed.txt
printf 'k\n' > 'файл.txt'
printf 'q\n' > 'quo"te.txt'
printf 'b\n' > 'back\slash.txt'
printf 't\n' > "$(printf 'tab\tname.txt')"
printf 'caf\351\n' > latin1.txt
git add -A && git commit -q -m base
git checkout -q -b feature
printf 'x\ny\n' > plain.txt
printf '\000\001\003binary\000more' > image.bin
git rm -q empty-removed.txt
printf 'k\nl\n' > 'файл.txt'
printf 'q\nr\n' > 'quo"te.txt'
printf 'b\nc\n' > 'back\slash.txt'
printf 't\nu\n' > "$(printf 'tab\tname.txt')"
printf 'caf\351\nth\351\n' > latin1.txt
git add -A && git commit -q -m change
write gaps
