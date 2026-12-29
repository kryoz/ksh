function flush() {
  frame = 0;
  const stick = atBottom();
  const writeThinking = () => {
    if (pending.thinking) thinkingChip().grow(pending.thinking);
  };
  const writeText = () => {
    if (!pending.text) return;
    if (!stream) openAssistant();
    stream.made.raw += pending.text;
    append(stream.body, pending.text);
  };
  // A batch keeps the order its first delta arrived in, so a reasoning segment and
  // an answer that share a frame land on screen in the order the model wrote them.
  if (pending.order === "text") {
    writeText();
    writeThinking();
  } else {
    writeThinking();
    writeText();
  }
  pending.text = "";
  pending.thinking = "";
  pending.order = "";
  if (stick) scrollDown();
}

function schedule() {
  if (!frame) frame = requestAnimationFrame(flush);
}

// openAssistant starts the block the next deltas write into. The answer of the
// model ends the chip run: calls that come after it stack into a new strip.
// The block is built here and not by block(): an answer streams in, and a block
// that opens on its first delta must not pull a reader who scrolled up back to
// the bottom of the page.
function openAssistant() {
  if (stream && !stream.closed) return stream;
  breakStrip();
  const node = document.createElement("div");
  node.className = "block assistant";
  // The text of the block is the answer as it grows: the copy mark reads it at
  // the click, so it takes the whole answer and not the last frame of it.
  const made = { raw: "" };
  node.appendChild(blockHead("assistant", { ts: Date.now(), text: () => made.raw }));
  const body = document.createElement("div");
  body.className = "body";
  node.appendChild(body);
  transcript().appendChild(node);
  stream = { node: node, body: body, made: made, closed: false };
}

// thinkingChip opens the reasoning chip on the first reasoning delta: reasoning
// is long, and streaming it into view buries the answer the model is writing,
// so only the size grows on screen and the text opens on click. The chip stays
// open only while reasoning is the last thing of the run: a call that lands
// after it closes the segment, and the next reasoning delta opens its own chip,
// so thinking runs in sequence with the calls instead of one glued block.
function thinkingChip() {
  if (thinkChip) return thinkChip;
  thinkChip = chip("spark", "thinking", payload("thinking", ""), "", "think");
  return thinkChip;
}

// closeStream ends the answer block and lays its text out as a document: the
// deltas streamed as plain text, so the answer is parsed once, at the close,
// instead of once per frame of a moving transcript.
function closeStream() {
  if (stream) {
    const stick = atBottom();
    mdRender(stream.body, stream.made.raw);
    stream.closed = true;
    // The rendered document is taller or shorter than the streamed plain
    // text, so a reader at the tail would be left above it.
    if (stick) scrollDown();
  }
  stream = null;
}
