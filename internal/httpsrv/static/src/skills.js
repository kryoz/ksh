// The skills of the project: the catalog the prompt lists, one card per skill, and
// the file behind a card. The panel is a thin client over the skills command, so a
// terminal and a browser read the same catalog.
function showSkills() {
  openPanel("Навыки проекта", (body) => {
    const list = document.createElement("div");
    list.textContent = "Читаю каталог...";
    body.appendChild(list);
    command("skills").then((r) => {
      if (!r.success) {
        list.textContent = r.error.code + ": " + r.error.message;
        return;
      }
      drawSkills(body, r.data);
    });
  });
}

// drawSkills fills the panel: the cards of the catalog and, under them, the report
// the terminal prints - the roots and the files discovery skipped are facts the
// panel must not swallow. A catalog with no cards is that report alone: it says
// why no skill is there.
function drawSkills(body, data) {
  body.textContent = "";
  const items = data.items || [];
  if (!items.length) {
    body.appendChild(plainBlock(data.text));
    return;
  }

  const hint = document.createElement("p");
  hint.className = "skills-hint";
  hint.textContent = "Кнопка «Использовать» вставляет триггер-фразу скилла в поле ввода: модель читает файл скилла по имени, без подбора по описанию.";
  body.appendChild(hint);

  for (const item of items) body.appendChild(skillCard(item));
  const folded = document.createElement("details");
  folded.className = "skills-report";
  const head = document.createElement("summary");
  head.textContent = "отчёт целиком";
  folded.appendChild(head);
  folded.appendChild(plainBlock(data.text));
  body.appendChild(folded);
}

// skillCard is one skill: the name, the side it came from, the description the
// prompt shows and the file the model reads. The title opens the file under the
// card, the way a memory record opens.
function skillCard(item) {
  const card = document.createElement("div");
  card.className = "skills-card";

  const title = document.createElement("div");
  title.className = "skills-title";
  title.setAttribute("role", "button");
  title.setAttribute("aria-expanded", "false");
  title.tabIndex = 0;
  title.title = "показать файл навыка";
  const name = document.createElement("span");
  name.className = "skills-name";
  name.textContent = item.name;
  const scope = document.createElement("span");
  scope.className = "skills-scope";
  scope.textContent = item.scope;
  title.appendChild(name);
  title.appendChild(scope);
  card.appendChild(title);

  const description = document.createElement("div");
  description.className = "skills-desc";
  description.textContent = item.description;
  card.appendChild(description);

  const path = document.createElement("div");
  path.className = "skills-path";
  path.textContent = item.path;
  card.appendChild(path);

  const use = document.createElement("button");
  use.type = "button";
  use.className = "skills-use";
  use.textContent = "Использовать";
  use.title = "Вставить триггер-фразу скилла в поле ввода";
  use.onclick = () => insertSkillTrigger(item.name);
  card.appendChild(use);

  let open = null;
  let inflight = null;
  // One read per card: a close and a fast reopen reuse the answer in flight.
  const toggle = () => {
    if (open) {
      open.remove();
      open = null;
      title.classList.remove("open");
      title.setAttribute("aria-expanded", "false");
      return;
    }

    open = document.createElement("div");
    open.className = "skills-body";
    open.textContent = "Читаю файл...";
    card.appendChild(open);
    title.classList.add("open");
    title.setAttribute("aria-expanded", "true");

    if (!inflight) {
      inflight = command("skills", { name: item.name }).then((r) => {
        inflight = null;
        // A card closed while the answer was in flight has nothing left to fill.
        if (!open) return;
        if (!r.success) {
          open.textContent = r.error.code + ": " + r.error.message;
          return;
        }
        open.textContent = "";
        open.appendChild(plainBlock(r.data.text));
      });
    }
  };
  title.onclick = toggle;
  title.onkeydown = (ev) => {
    if (ev.key === "Enter" || ev.key === " ") {
      ev.preventDefault();
      toggle();
    }
  };

  return card;
}

// skillTrigger is the deterministic phrase that names one skill: no model
// picks it, the name is the catalog name, so the prompt note can treat a named
// skill as a must-read instead of a match by description.
function skillTrigger(name) {
  return 'Use the skill "' + name + '": ';
}

// insertSkillTrigger puts the trigger of one skill into the draft at the caret,
// closes the panel and leaves the caret after the phrase for the task itself.
// A draft that already names the skill is left alone: a second pick of the same
// skill does not stack the phrase.
function insertSkillTrigger(name) {
  const input = $("input");
  // Only an actual trigger counts as a duplicate: a name quoted in passing
  // in the draft does not block inserting the trigger for it.
  if (input.value.includes('Use the skill "' + name + '"')) {
    $("modal").close();
    input.focus();
    return;
  }
  const start = input.selectionStart == null ? input.value.length : input.selectionStart;
  const end = input.selectionEnd == null ? start : input.selectionEnd;
  let phrase = skillTrigger(name);
  // A caret right after text would glue the phrase onto it.
  if (start > 0 && !/\s/.test(input.value.charAt(start - 1))) phrase = " " + phrase;
  input.value = input.value.slice(0, start) + phrase + input.value.slice(end);
  saveDraft();
  const pos = start + phrase.length;
  $("modal").close();
  input.focus();
  input.setSelectionRange(pos, pos);
}

// plainBlock is pre-formatted text in the dialog: a report the server rendered and
// a skill file are text the page shows as it arrived.
function plainBlock(text) {
  const box = document.createElement("pre");
  box.className = "plain";
  box.textContent = text || "";

  return box;
}
