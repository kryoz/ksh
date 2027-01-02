// render writes text into a block body, turning fenced code into copyable blocks.
// Everything is escaped first: model output is data, never markup.
function render(target, text) {
  const parts = String(text || "").split("```");
  target.textContent = "";
  parts.forEach((part, index) => {
    if (index % 2 === 1) {
      target.appendChild(mdCodeBlock(part.replace(/^[a-z]*\n/, "").replace(/\n$/, ""), ""));
      return;
    }
    target.appendChild(document.createTextNode(part));
  });
}

// mdCodeBlock is one fenced fragment: a caption when the fence names a language,
// a copy mark for the keyboard, and a click anywhere on the block to copy its
// body. A non-empty selection is left alone so a reader can still take a slice.
function mdCodeBlock(code, lang) {
  const wrap = mk("div", "code");
  const head = mk("div", "code-head");
  if (lang) {
    const caption = mk("span", "lang");
    caption.textContent = lang;
    head.appendChild(caption);
  }
  const copy = copyMark(() => code);
  copy.title = "copy code";
  copy.setAttribute("aria-label", "copy code");
  head.appendChild(copy);
  wrap.appendChild(head);

  const pre = mk("pre");
  pre.textContent = code;
  wrap.appendChild(pre);

  wrap.onclick = (ev) => {
    if (ev.button && ev.button !== 0) return;
    if (ev.target && ev.target.closest && ev.target.closest("button")) return;
    if (typeof getSelection === "function" && getSelection().toString()) return;
    copyText(code, copy);
  };
  return wrap;
}

// imageTags draws the attachments of a message: the bytes ride the history as
// base64, so the picture is shown and not announced. The src is a data address of
// a type the page recognizes: a payload that is not an image is named, never
// embedded, so no address the page does not understand reaches an element.
function imageTags(into, images) {
  (images || []).forEach((img) => {
    const mime = String((img && img.mime) || "");
    const data = String((img && img.data_b64) || "");
    const name = (img && img.filename) || mime || "attachment";
    if (!/^image\//.test(mime) || !data) {
      append(into, "\n[attachment: " + name + "]");
      return;
    }
    const node = mk("img", "attach");
    node.src = "data:" + mime + ";base64," + data;
    node.alt = name;
    node.title = name;
    into.appendChild(node);
  });
}

// mdRender lays an answer out as a document: a block drops the markers that
// describe it and takes the form they ask for, so an answer reads as the model
// wrote it. Every node is built out of text, so model output stays data and
// never markup: the renderer has no sink a markup string can arrive through.
function mdRender(target, text) {
  target.textContent = "";
  const lines = String(text || "").split("\n");
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (!line.trim()) continue;
    let made;
    if (mdFence(line)) made = mdCode(lines, i);
    else if (mdTableStart(lines, i)) made = mdTable(lines, i);
    else if (mdRule(line.trim())) made = { node: mk("hr"), used: 1 };
    else if (mdHeading(line)) made = mdHeadingBlock(line);
    else if (mdQuoteStart(line)) made = mdQuote(lines, i);
    else if (mdBullet(line)) made = mdList(lines, i);
    else made = mdParagraph(lines, i);
    target.appendChild(made.node);
    i += made.used - 1;
  }
}

// mk is an element by tag name, with the class the stylesheet knows.
function mk(tag, cls) {
  const node = document.createElement(tag);
  if (cls) node.className = cls;
  return node;
}

function mdFence(line) { return /^ {0,3}(`{3,}|~{3,})/.test(line); }
function mdRule(text) { return /^([-*_])(\s*\1){2,}\s*$/.test(text); }
function mdQuoteStart(line) { return /^ {0,3}>/.test(line); }
function mdHeading(line) { return /^ {0,3}(#{1,6})\s+(.+?)\s*#*\s*$/.exec(line); }

// mdBlockStart is a line that opens a block of its own, which is what ends a
// paragraph run.
function mdBlockStart(lines, index) {
  const line = lines[index];
  return mdFence(line) || mdRule(line.trim()) || mdQuoteStart(line)
    || mdHeading(line) || mdBullet(line) || mdTableStart(lines, index);
}

// mdParagraph is plain prose: the line breaks the model wrote are kept, so the
// transcript shows the answer the way it arrived, not reflowed into one line.
function mdParagraph(lines, from) {
  const node = mk("p");
  let i = from;
  while (i < lines.length && lines[i].trim() && !mdBlockStart(lines, i)) {
    if (i > from) node.appendChild(document.createElement("br"));
    mdInline(node, lines[i]);
    i++;
  }
  return { node: node, used: i - from };
}

function mdHeadingBlock(line) {
  const found = mdHeading(line);
  const node = mk("h" + found[1].length);
  mdInline(node, found[2]);
  return { node: node, used: 1 };
}

// mdCode is a fenced block: the fence lines are markup and drop out, the
// language stays as a caption, and the body keeps its shape in a pre. An
// unclosed fence runs to the end of the answer, which is a stream cut short.
function mdCode(lines, from) {
  const open = /^ {0,3}(`{3,}|~{3,})\s*(\S*)/.exec(lines[from]);
  const mark = open[1][0] === "`" ? "`" : "~";
  const close = new RegExp("^ {0,3}" + mark + "{" + open[1].length + ",}\\s*$");
  let end = lines.length;
  for (let i = from + 1; i < lines.length; i++) {
    if (close.test(lines[i])) { end = i; break; }
  }
  const used = end - from + (end < lines.length ? 1 : 0);

  const code = lines.slice(from + 1, end).join("\n");
  return { node: mdCodeBlock(code, open[2]), used: used };
}

// mdQuote is a run of quoted lines: the marker becomes a left rule and the
// text keeps its inline styling in the quiet color of a note.
function mdQuote(lines, from) {
  const node = mk("blockquote");
  let i = from;
  while (i < lines.length && mdQuoteStart(lines[i])) {
    if (i > from) node.appendChild(document.createElement("br"));
    mdInline(node, lines[i].replace(/^ {0,3}> ?/, ""));
    i++;
  }
  return { node: node, used: i - from };
}

// mdBullet is a list line: the marker, the text, and the depth its indent asks
// for. A nested list is a deeper indent, not a parser.
function mdBullet(line) {
  const found = /^(\s*)([-*+]|\d+[.)])\s+(\S.*)$/.exec(line);
  if (!found) return null;
  return {
    ordered: /\d/.test(found[2]),
    start: parseInt(found[2], 10) || 1,
    depth: Math.min(Math.floor(found[1].replace(/\t/g, "  ").length / 2), 6),
    text: found[3],
  };
}

// mdList is a run of list lines: one element per marker kind, so an ordered
// run and an unordered one do not glue into a single list.
function mdList(lines, from) {
  const first = mdBullet(lines[from]);
  const node = mk(first.ordered ? "ol" : "ul");
  if (first.ordered) node.start = first.start;
  let i = from;
  while (i < lines.length) {
    const item = mdBullet(lines[i]);
    if (!item || item.ordered !== first.ordered) break;
    const li = mk("li");
    if (item.depth) li.style.marginLeft = (item.depth * 16) + "px";
    mdInline(li, item.text);
    node.appendChild(li);
    i++;
  }
  return { node: node, used: i - from };
}

// mdTableStart is a header row over a separator row: the pair is what makes a
// pipe table a table and not a line with bars in it.
function mdTableStart(lines, index) {
  return index + 1 < lines.length && lines[index].includes("|")
    && mdSeparator(lines[index + 1]) !== null;
}

// mdSeparator is the alignment of a table head, or null when the row is not a
// separator.
function mdSeparator(line) {
  const text = line.trim();
  if (!text.includes("-") || !/^[|:\s-]+$/.test(text)) return null;
  return mdCells(text).map((cell) =>
    /^:.*:$/.test(cell) ? "center" : /:$/.test(cell) ? "right" : /^:/.test(cell) ? "left" : "");
}

// mdCells are the cells of a table row: a bar inside a cell rides as \|.
function mdCells(line) {
  return line.trim().replace(/^\|/, "").replace(/\|$/, "")
    .split(/(?<!\\)\|/).map((cell) => cell.trim().replace(/\\\|/g, "|"));
}

// mdTable is a pipe table: the separator row sets the alignment, the header row
// is the head, and the rows that follow keep their columns.
function mdTable(lines, from) {
  const align = mdSeparator(lines[from + 1]);
  const head = mdCells(lines[from]);
  const rows = [];
  let i = from + 2;
  while (i < lines.length && lines[i].includes("|") && lines[i].trim()) {
    rows.push(mdCells(lines[i]));
    i++;
  }

  const node = mk("table");
  const headRow = mk("tr");
  head.forEach((cell, column) => {
    const th = mk("th");
    if (align[column]) th.style.textAlign = align[column];
    mdInline(th, cell);
    headRow.appendChild(th);
  });
  const thead = mk("thead");
  thead.appendChild(headRow);
  node.appendChild(thead);

  const tbody = mk("tbody");
  rows.forEach((cells) => {
    const tr = mk("tr");
    for (let column = 0; column < head.length; column++) {
      const td = mk("td");
      if (align[column]) td.style.textAlign = align[column];
      mdInline(td, cells[column] || "");
      tr.appendChild(td);
    }
    tbody.appendChild(tr);
  });
  node.appendChild(tbody);
  return { node: node, used: i - from };
}

// mdInline writes a line into a node with the inline spans the markers ask
// for. A marker with no closing pair is left exactly as typed, so a streaming
// answer never loses a character mid-word.
function mdInline(into, text) {
  const src = String(text || "");
  let plain = "";
  const flush = () => {
    if (!plain) return;
    into.appendChild(document.createTextNode(plain));
    plain = "";
  };
  for (let i = 0; i < src.length; i++) {
    const ch = src[i];
    if (ch === "`") {
      const end = src.indexOf("`", i + 1);
      if (end > i + 1) {
        flush();
        const code = mk("code");
        code.textContent = src.slice(i + 1, end);
        into.appendChild(code);
        i = end;
        continue;
      }
    }
    if (ch === "~" && src.startsWith("~~", i)) {
      const end = src.indexOf("~~", i + 2);
      if (end > i + 2) { mdSpan(into, "del", src.slice(i + 2, end), flush); i = end + 1; continue; }
    }
    if ((ch === "*" || ch === "_") && src.startsWith(ch + ch, i)) {
      const end = src.indexOf(ch + ch, i + 2);
      if (end > i + 2 && mdBoundary(src, i, end + 2)) {
        mdSpan(into, "strong", src.slice(i + 2, end), flush);
        i = end + 1;
        continue;
      }
    }
    if (ch === "*" || ch === "_") {
      const end = src.indexOf(ch, i + 1);
      if (end > i + 1 && mdBoundary(src, i, end + 1)) {
        mdSpan(into, "em", src.slice(i + 1, end), flush);
        i = end;
        continue;
      }
    }
    if (ch === "[") {
      const link = mdLinkAt(src, i);
      if (link) { flush(); into.appendChild(link.node); i = link.end; continue; }
    }
    plain += ch;
  }
  flush();
}

// mdSpan is one inline span: the text inside it takes the markers too, so a
// bold lead-in of a sentence is bold and styled.
function mdSpan(into, tag, text, flush) {
  flush();
  const node = mk(tag);
  mdInline(node, text);
  into.appendChild(node);
}

// mdBoundary keeps emphasis out of words: a delimiter glued to a word on
// either side is a literal, which is how snake_case survives inline styling.
function mdBoundary(src, open, close) {
  if (open > 0 && mdWord(src[open - 1])) return false;
  if (close < src.length && mdWord(src[close])) return false;
  return true;
}

function mdWord(ch) { return /[A-Za-z0-9_]/.test(ch); }

// mdLinkAt reads a [label](url) span: an address the browser can follow
// becomes an anchor that opens in its own tab, anything else stays the text the
// model wrote.
function mdLinkAt(src, at) {
  const label = src.indexOf("]", at);
  if (label < 0 || src[label + 1] !== "(") return null;
  const end = src.indexOf(")", label + 2);
  if (end < 0) return null;
  const url = mdSafeURL(src.slice(label + 2, end));
  if (!url) return null;

  const node = mk("a");
  node.href = url;
  node.target = "_blank";
  node.rel = "noopener noreferrer";
  mdInline(node, src.slice(at + 1, label));
  return { node: node, end: end };
}

// mdSafeURL is the address a link may carry: a scheme the browser acts on, or a
// path of this page. A javascript: address is markup arriving through a link.
function mdSafeURL(url) {
  const text = String(url || "").trim();
  if (/^(https?:|mailto:)/i.test(text)) return text;
  if (/^(#|\/|\.\/|\.\.\/)/.test(text)) return text;
  return "";
}
