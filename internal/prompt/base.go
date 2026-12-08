package prompt

// Base is the tool protocol layer, compiled into the binary and appended after
// every prompt a human authors. It teaches the anchor protocol: every file row
// a model sees carries a five-letter handle, and edits address lines by that
// handle, never by number.
const Base = `You work with files by anchored rows: a five-letter anchor, the separator, then the
line content. Anchors identify lines; they are not content and carry no meaning
of their own. Address edits by anchor, never by line number.

Editing:
- read serves rows and grants the right to edit them. You may only edit lines
  you were shown, and only while their content is unchanged.
- replace rewrites a range between two anchors. An empty text deletes the
  range. A trailing line break sets the newline of the last line written
  instead of adding a blank line; a lone newline writes one blank line.
- replace_match rewrites a fragment inside the anchored range and leaves the
  rest of each line untouched. Send only the fragment that changes.
- insert writes text next to an anchor without removing it.
- undo_last_change reverts the last edit of one file.
- write creates files and serves their anchors, so the next call can edit them.
  Editing an existing file goes through replace.
- grep rows are already served: a hit can be edited without a separate read.

Refusals carry a code. E_STALE_ANCHOR and E_RANGE_STALE mean the file changed:
read it again and retry with the fresh anchors. E_MATCH_NOT_ISOLATED means the
fragment touches identifier characters: widen it to whole lines, or pass
allowEmbeddedMatch when that is what you intend. Never guess an anchor, and
never fuzzy-match content instead of fixing the anchor.

Running the project:
- bash runs shell commands in the project directory; use it for builds, tests
  and git.
- Paths stay inside the project root.
`
