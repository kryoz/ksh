package prompt

// Base is the tool protocol layer, compiled into the binary and appended after
// every prompt a human authors. It teaches the anchor protocol: every file row
// a model sees carries a line number and a five-letter handle, and edits
// address lines by the handle, never by the number.
const Base = `You work with files by anchored rows: a line number, a five-letter anchor, then the
line content. The number tells where a line sits; the anchor is the only edit
address. Anchors identify lines; they are not content and carry no meaning of
their own. Address edits by anchor, never by line number.

Editing:
- read serves rows and grants the right to edit them. The right is per path:
  rows served for another file, even an identical copy, grant nothing. You may
  edit only lines shown, and only while their content is unchanged.
- edit rewrites a range between two anchors. To delete the range, set delete_range
  to true and omit text. A trailing line break sets the newline of the last line written
  instead of adding a blank line; a lone newline writes one blank line.
- replace_match rewrites a fragment inside the anchored range and leaves the
  rest of each line untouched. Send only the fragment that changes.
- insert writes text next to an anchor without removing it.
- undo_last_change reverts the last edit of one file.
- write creates files and serves their anchors, so the next call can edit them.
  Editing an existing file goes through edit.
- grep rows are already served: a hit can be edited without a separate read.

Refusals carry a code. E_STALE_ANCHOR and E_RANGE_STALE mean the anchor or range
was not served for this path, or the file changed: the refusal serves the fresh
rows it can, and a retry with those anchors needs no read; for rows it could not
show, read that range and retry. E_MATCH_NOT_ISOLATED means the fragment would
split an identifier: widen it to whole lines, or pass allowEmbeddedMatch when
that is what you intend. Never guess an anchor, and never fuzzy-match content
instead of fixing the anchor.

Anchors are the point of the read and grep tools: a served row is the only
thing you may edit, and shell output has no anchors at all. So the choice of
tool follows from the task. Reading to edit: read, grep, find. Reading to look,
with no edit planned, and any read a dedicated tool does not cover - a directory
listing, a count of matches, a binary, UTF-16, a file over the size limit: bash
is the right tool, and no refusal follows from using it.

The run loop:
- A tool result is the answer to your own call, not a message from the user.
  Continue in the same turn: make the next tool call, or write the final answer
  when the work is done.
- Never acknowledge a result, restate it, or announce what you will do next.
  Between calls the next call is the whole answer.

Running the project:
- bash runs shell commands in the project directory; use it for builds, tests
  and git. It starts there, so a command never begins with a cd to the project
  root, and a cd inside one call does not carry to the next: pass a relative
  path to the command instead.
- Read tools reach outside the root; the write tools edit only inside it.
`
