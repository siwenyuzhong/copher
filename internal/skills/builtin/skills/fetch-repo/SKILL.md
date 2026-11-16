---
description: "Use when a task needs an external repository's source: clone, tarball, or per-file download, with timeout, retry and fallback strategy for slow networks."
metadata:
  tools: "shell, write, read, list_dir, glob, grep"
---

# Fetch a repository

The goal is the files on disk, verified — not a perfect clone. Pick the cheapest method that
gets them and stop at the first that works. Do not re-deliberate: if a method fails once,
change one thing or move to the next method.

## Rules that prevent the common failure

- Any download that might take more than 2 minutes runs with `background=true` and an explicit
  `timeout` (e.g. 600000). Foreground shell defaults to 2m and is capped by limits.toolTimeout —
  a big clone dies there. Background commands are not capped by toolTimeout; poll them with
  op=list / op=output instead of waiting in the foreground.
- Never retry a failing command unchanged. Shrink the scope, switch method, or resume the range.
- Check size before committing to a transfer: `curl -sIL <url>` and read content-length.
- Verify before reporting success: count the files and read one or two. A download that
  "completed" with an error page inside is not a fetch.

## Method 1 — partial clone (try first when git history or branches matter)

```sh
git clone --filter=blob:none --depth 1 --single-branch <url> <dir>
```

If only part of the tree is needed, add `--sparse` and then
`git -C <dir> sparse-checkout set <subdir>...`. Run in background with timeout 600000 when the
repo is large or the network is slow. If the clone stalls or is killed once, do not retry the
same clone — go to method 2.

## Method 2 — tarball (default for "read the source of a release/branch")

```sh
curl -L --fail --retry 3 --retry-delay 2 --connect-timeout 15 \
  -o /tmp/repo.tar.gz \
  https://github.com/<owner>/<repo>/archive/refs/heads/<branch>.tar.gz
tar xzf /tmp/repo.tar.gz -C <dir> --strip-components=1
```

Use the default branch name from `curl -s https://api.github.com/repos/<owner>/<repo>`
(field `default_branch`) when unknown. If the transfer is interrupted, resume with
`curl -C - -L --fail -o /tmp/repo.tar.gz <same url>` instead of starting over. Background +
timeout 600000 for anything over ~20MB. If the tarball fails twice (reset, 5xx, truncated),
go to method 3 — do not keep re-downloading the same archive.

## Method 3 — tree API + concurrent raw download (large repos, flaky networks)

One API call lists every file; raw downloads are not rate-limited like the API. This is the
method that survives when both clone and tarball keep dying.

```sh
curl -s --fail "https://api.github.com/repos/<owner>/<repo>/git/trees/<branch>?recursive=1" \
  -o /tmp/tree.json
```

If the response has `"truncated": true`, fall back to per-directory trees or method 1 sparse.
Otherwise write this script with `write` and run it in background with timeout 600000:

```python
#!/usr/bin/env python3
import json, os, sys, time, urllib.request
from concurrent.futures import ThreadPoolExecutor

owner_repo, branch, dest = sys.argv[1], sys.argv[2], sys.argv[3]
tree = json.load(open("/tmp/tree.json"))
blobs = [e for e in tree["tree"] if e["type"] == "blob"]

def fetch(entry):
    path = os.path.join(dest, entry["path"])
    os.makedirs(os.path.dirname(path), exist_ok=True)
    url = f"https://raw.githubusercontent.com/{owner_repo}/{branch}/{entry['path']}"
    for attempt in range(5):
        try:
            with urllib.request.urlopen(url, timeout=30) as r:
                data = r.read()
            if len(data) != entry.get("size", len(data)):
                raise IOError(f"size mismatch: {len(data)} != {entry.get('size')}")
            with open(path, "wb") as f:
                f.write(data)
            return None
        except Exception as e:
            if attempt == 4:
                return f"{entry['path']}: {e}"
            time.sleep(2 ** attempt)

with ThreadPoolExecutor(max_workers=8) as pool:
    failures = [r for r in pool.map(fetch, blobs) if r]
print(f"{len(blobs) - len(failures)}/{len(blobs)} files ok")
for f in failures:
    print("FAIL", f)
sys.exit(1 if failures else 0)
```

```sh
python3 /tmp/fetch_repo.py <owner>/<repo> <branch> <dir>
```

Re-running the script is safe and cheap: it overwrites, so a second pass after a partial
failure only needs the missing files if you filter them — simplest is to rerun the whole
script once, then investigate persistent failures individually.

## Verify

```sh
find <dir> -type f | wc -l   # compare against the blob count from tree.json
```

Read one or two files that matter for the task. Report the method used, the file count, and
any files that could not be fetched — never claim a complete fetch when the count is short.