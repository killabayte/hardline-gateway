"""Writes the list of changed files that Bitbucket documents for a diff.

Standard input is what `git diff --raw -z --numstat` writes: first one
record of states for each file, then one record of counts for each. The
output is one page of `diffstat` objects with the fields that Hardline reads.
"""
import json
import sys

fields = sys.stdin.buffer.read().split(b"\0")
states, i = [], 0
while i < len(fields) and fields[i].startswith(b":"):
    letter = fields[i].split(b" ")[4][:1].decode()
    paths = [fields[i + 1]] if letter != "R" else [fields[i + 1], fields[i + 2]]
    states.append((letter, [p.decode() for p in paths]))
    i += 1 + len(paths)
counts = []
while i < len(fields) and fields[i]:
    added, removed, path = fields[i].split(b"\t", 2)
    i += 1 if path else 3
    counts.append((0 if added == b"-" else int(added), 0 if removed == b"-" else int(removed)))
assert len(states) == len(counts), (len(states), len(counts))

def file(path):
    return {"type": "commit_file", "path": path, "escaped_path": path}

values = []
for (letter, paths), (added, removed) in zip(states, counts):
    status = {"A": "added", "D": "removed", "M": "modified", "R": "renamed", "T": "modified"}[letter]
    values.append({
        "type": "diffstat",
        "status": status,
        "lines_added": added,
        "lines_removed": removed,
        "old": None if status == "added" else file(paths[0]),
        "new": None if status == "removed" else file(paths[-1]),
    })
json.dump({"pagelen": 500, "values": values, "page": 1, "size": len(values)}, sys.stdout, indent=1, ensure_ascii=False)
sys.stdout.write("\n")
