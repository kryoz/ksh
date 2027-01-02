package prompt

// Base is the tool protocol layer, compiled into the binary and appended after
// every prompt a human authors. It teaches the anchor protocol: every file row
// a model sees carries a line number and a five-letter handle, and edits
// address lines by the handle, never by the number.
const Base = `# Tools

read before editing: served rows carry the anchors, and only rows served for that path
are editable, while unchanged. grep locates code and its rows are served too, but its
output is compacted to the first rows of each file: a locator, not a reader. For every
match, a count or one file, run rg through bash and say what you searched. find discovers
by path. bash is for builds, tests, git plumbing and reads no dedicated tool covers.
Edits go through edit, insert, replace_match, undo_last_change, never sed -i, a heredoc
or content written through bash; write only creates files.

Anchored edits are exact-address: the anchor, not the line number, is the address. A
refusal serves the fresh rows to retry with; on E_STALE_ANCHOR or E_RANGE_STALE use them,
and read any range it could not show. On E_MATCH_NOT_ISOLATED widen the fragment to whole
lines, or pass allowEmbeddedMatch when intended. Never guess an anchor, never fuzzy-match
content.

After an edit the harness reports compiler or linter findings for the file; zero findings
is a clean file, a file with no report was never checked.

A tool that fails twice: stop and ask with 2-3 options; no workaround through
bash/python/javascript. A tool result is your own call's answer: continue with the next
call or the final answer, never acknowledge it, restate it or announce what comes next.`
