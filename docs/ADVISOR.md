# Advisor — второй агент-ревьюер на сессии

Техническое задание на реализацию режима advisor в ksh по образцу oh-my-pi.
Референс: `../oh-my-pi/packages/coding-agent/src/advisor/` и
`../oh-my-pi/docs/advisor-watchdog.md`. В ksh advisor — постоянный фоновый
агент на сессию, а не одноразовый child-run: он следит за основным агентом,
ревьюит дельты транскрипта и вставляет замечания в ход основного агента.

## 1. Цель и границы

### Цель

Основной агент работает под наблюдением второй модели. Advisor видит только
новые сообщения с прошлого ревью, проверяет спорные места read-only
инструментами и возвращает замечания с severity. `nit` не прерывает работу,
`concern` и `blocker` могут вернуть ход, который основной агент уже завершил.

### Не входит в первый вариант

- Несколько специализированных advisor (ростер `WATCHDOG.yml`).
- Fallback-цепочки моделей при отказе провайдера.
- `syncBacklog: strict` — ожидание ревью до завершения хода основного агента.
- Advisor для child-run (`research`, `todoist`).
- Мутирующие инструменты advisor (`edit`, `write`, `bash`).
- Редактирование конфигурации из UI (как `/advisor configure` в oh-my-pi).

## 2. Поведение

### 2.1 Включение

Advisor выключен по умолчанию. Включается конфигурацией:

```json
{
  "advisor": {
    "enabled": true,
    "model": "review-model",
    "reviewMode": "turn",
    "reviewInterval": 5,
    "continueSeverity": "blocker",
    "immuneTurns": 3,
    "maxNotesPerUpdate": 4,
    "budgetRequests": 12
  }
}
```

`model` — id из каталога `models.json`. Если `enabled: true`, а `model`
пустой или не найден в каталоге — advisor не стартует, проект собирается
нормально, в лог пишется предупреждение. Advisor не должен ронять сессию
из-за своей конфигурации.

Сессионное переключение через `/advisor on|off|status` не меняет
`config.json`. Оно действует до конца сессии или до смены сессии
(`new_session`, `resume_session`, переключение проекта).

### 2.2 Триггер ревью

Ревью запускается на границе хода основного агента: после того, как ход
завершён и в сессию дописаны ассистентское сообщение и результаты
инструментов. Основной агент не ждёт advisor: дельта кладётся в очередь
watcher'а, ревью идёт в отдельной горутине.

Режимы:

- `turn` (по умолчанию): ревью на каждый завершённый ход.
- `agent-end`: ревью только когда ход завершён без продолжения — то есть
  основной агент дал финальный ответ и не собирается делать следующий
  вызов модели. Ходы с tool-call'ами в `agent-end` накапливаются и
  ревьюятся одним пакетом при завершении.

`reviewInterval > 1`: ревью только на каждом N-м допустимом событии.
Пропущенные дельты не теряются: они накапливаются и отправляются вместе
со следующей запланированной дельтой.

### 2.3 Дельта

Advisor получает только сообщения, появившиеся с прошлого ревью, начиная
со старшего. Курсор — индекс в `Session.Messages()` на момент последнего
собранного ревью. При включённом advisor в середине сессии курсор
инициализируется в текущую длину истории: advisor не перечитывает старую
беседу при первом включении.

Дельта рендерится как текстовая сводка для advisor'а: роль, содержимое,
tool-call'ы с именами и аргументами, результаты инструментов. Advisor не
получает системный промпт основного агента и не видит заметки, которые сам
уже отправил (фильтр по маркеру `<advisory>` / записи advisor-заметок в
истории основного агента).

При переписывании истории — компакция (`/compact`), смена сессии, resume —
курсор сбрасывается, advisor получает перепримеченный контекст: следующее
ревью строится по bounded-истории после границы компакции.

### 2.4 Инструменты advisor

Advisor — полный агент на своём `core.Agent` с собственным файлом сессии.
Доступны только read-only инструменты:

- `read`, `grep`, `find`, `lsp_diagnostics`, `web_fetch`, `web_search`
- `advise` — единственный способ сообщить замечание

`advise` принимает `note` (строка) и опциональный `severity`:
`nit` (по умолчанию), `concern`, `blocker`.

Advisor не имеет доступа к `bash`, `edit`, `write`, `insert`,
`replace_match`, `undo_last_change`, `todo`, `research`, `recall`,
`memory_*`. Реестр собирается как у `researchAllows`, плюс `advise`.

### 2.5 Severity и доставка

| Severity | Смысл | Доставка |
|---|---|---|
| `nit` | Немота, стиль, низкий риск | Не прерывает. Уходит в хвост следующего запроса основного агента (`pendingTail`) или в `Steer` на границе хода. |
| `concern` | Материальный риск, неверное направление | Прерывает: `Steer` при активном ходе, `FollowUp` после остановки. |
| `blocker` | Продолжение явно потратит работу или даст сломанный результат | Прерывает всегда, даже после финального ответа. |

Правила доставки:

- При активном ходе `concern`/`blocker` идут через `Agent.Steer` и
  доставляются на следующей границе хода через `drainSteers`.
- После завершения хода (основной агент idle) `concern`/`blocker` пробуждают
  агента через `FollowUp`/`Prompt`, только если severity не ниже
  `continueSeverity`. Заметка ниже порога сохраняется как карточка и
  доезжает со следующим сообщением пользователя.
- `nit` никогда не пробуждает завершённый ход.
- После прерывания пользователем (`Abort`) advisor не авто-возобновляет
  остановленный ход: заметка сохраняется как карточка.
- `immuneTurns` (по умолчанию 3): после доставки `concern`/`blocker`
  последующие `concern` понижаются до `nit` на N завершённых ходов
  основного агента. `blocker` иммунитет не соблюдает.

### 2.6 Emission guard

Перед доставкой каждая заметка проходит фильтр:

1. Нормализация: нижний регистр, схлопывание пробелов, удаление
   пунктуации. Повтор той же заметки на равном или меньшем severity
   отбрасывается. Повышение severity (`nit` → `concern` → `blocker`)
   пропускается.
2. Пустые и контентно-пустые фразы отбрасываются: `stop`, `done`,
   `lgtm`, `no issue`, `nothing to add` и т.п.
3. Бюджет: не более `maxNotesPerUpdate` (по умолчанию 4) не-blocker
   заметок на одно ревью. `blocker` не ограничен.

Отклонённая заметка получает честный ack в результате `advise`:
`Dropped: already raised.`, `Dropped: nothing actionable.`,
`Dropped: this update's advice budget is spent.`

### 2.7 Промпт advisor

Собственный системный промпт, слот `ADVISOR.md` по образцу
`RESEARCH.md`/`TODOIST.md`: глобальный `~/.ksh/ADVISOR.md`, затем
проектный `.ksh/ADVISOR.md`, затем встроенный текст. Файл читается один
раз при сборке проекта и не меняется под работающей сессией.

Встроенный промпт: advisor — ревьюер, а не исполнитель. Молчание
предпочтительнее замечания. Замечания только по конкретному риску или
доказанному факту из транскрипта. Не переспрашивать про намерения
пользователя, не требовать уточнения, не полировать стиль. `blocker`
только при явном противоречии инструкции, незавершённой работе, заявленном
успехе без проверки.

Опциональный файл `WATCHDOG.md` (`~/.ksh/WATCHDOG.md`,
`.ksh/WATCHDOG.md`, ищем вверх до корня репозитория) добавляется в
системный промпт advisor как приоритеты ревью. Не входит в контекст
основного агента.

## 3. Конфигурация

Новая секция `advisor` в `config.json` (глобальный и проектный, проектный
перекрывает глобальный, как у `research`/`todoist`).

| Ключ | Тип | По умолчанию | Смысл |
|---|---|---|---|
| `enabled` | bool | `false` | Мастер-переключатель. |
| `model` | string | `""` | Id модели из `models.json`. Пусто — advisor не стартует. |
| `reviewMode` | string | `"turn"` | `turn` или `agent-end`. |
| `reviewInterval` | int | `5` | Ревью на каждом N-м допустимом событии. |
| `continueSeverity` | string | `"blocker"` | Минимальный severity для пробуждения завершённого хода. По умолчанию только `blocker` стартует ход без запроса пользователя; `concern` как порог — явная настройка. |
| `immuneTurns` | int | `3` | Ходов иммунитета после прерывания. `0` — без иммунитета. |
| `maxNotesPerUpdate` | int | `4` | Максимум не-blocker заметок на ревью, диапазон 1–32. |
| `budgetRequests` | int | `12` | Бюджет model-вызовов на одно ревью. |

Переключатель окружения: `KSH_ADVISOR_ENABLED` (как `KSH_RESEARCH_ENABLED`).
`KSH_ADVISOR_MODEL` — опционально, перекрывает `model` из конфига.

Недопустимые значения клампятся, а не роняют сборку: `reviewMode` не в
списке → `turn`; `reviewInterval < 1` → `1`; `maxNotesPerUpdate` вне
1–32 → кламп; неизвестный `continueSeverity` → `blocker`.

## 4. Архитектура

### 4.1 Новые компоненты

- `internal/advisor/` — runtime watcher'а, рендер дельты, emission guard,
  доставка заметок. Не зависит от транспорта.
- `internal/prompt/advisorhead.go` — встроенный промпт и загрузка слота
  `ADVISOR.md` по образцу `researchhead.go`.
- `internal/tools/advise.go` — инструмент `advise` advisor'а.
- `internal/config/advisor.go` — загрузка секции `advisor`, `LoadAdvisor`.
- Конфиг advisor — отдельный тип `advisor.Config` в `internal/advisor`;
  `internal/config` только парсит JSON-секцию и отдаёт его. `child.Config`
  не трогаем: advisor не идёт через `child.Runner` (см. 4.2).

### 4.2 Почему не `child.Runner`

`child.Runner.Run` — одноразовый прогон: строит агента, делает один
`Prompt`, ждёт завершения. Advisor — долгоживущий: один агент на сессию,
много ревью, состояние между ревью (курсор, emission guard, иммунитет).
Поэтому advisor строится напрямую на `core.New`, как `child.Runner`, но
живёт в `internal/advisor.Runtime` и управляется горутиной watcher'а.

Модель advisor — отдельная: `Runner` берёт `parent.Model()`, advisor
берёт модель из `advisor.model` через `config.Catalog.Get`. Если модель
не найдена — advisor не стартует, сессия работает без него.

### 4.3 Хук на границу хода

`core.Agent` получает опциональный колбэк в `Config`:

```go
// OnTurnEnd is called after a turn completes: assistant message and tool
// results are already appended to the session. The hook is called with
// willContinue=true when the loop is about to make another model call,
// and willContinue=false on the final answer. Nil keeps the run silent.
OnTurnEnd func(willContinue bool)
```

Вызывается из `runOnce` после `EventTurnEnd`, до проверки `len(calls) == 0`.
Колбэк не блокирует основной агент: `Runtime.Notify` кладёт дельту в
очередь и возвращает сразу; ревью выполняется в горутине watcher'а.

Альтернатива (не выбрана): подписка на `EventTurnEnd` через `Hub`.
Колбэк проще и не зависит от транспорта; `EventTurnEnd` остаётся для
клиентов.

### 4.4 Жизненный цикл

- Сборка проекта: `LoadAdvisor` → если `enabled` и модель найдена,
  строится `advisor.Runtime` и подключается к `core.Agent` через
  `OnTurnEnd`. Если модель не найдена — предупреждение в лог, advisor
  отсутствует.
- Включение/выключение в сессии: `/advisor on` строит runtime (если
  ещё нет), `/advisor off` останавливает горутину и сбрасывает курсор.
  Перезагрузка `WATCHDOG.md`/`ADVISOR.md` при `on` (как в oh-my-pi).
- Смена сессии (`new_session`, `resume_session`): runtime сбрасывается,
  курсор на текущую длину истории, emission guard очищается.
- `Abort` основного агента: ревью в полёте отменяется через контекст
  watcher'а; незавершённая дельта остаётся в очереди и не теряется.
- Ошибка ревью: ретрай до 3 раз с backoff, затем дельта отбрасывается,
  в лог предупреждение. Три подряд отброшенных дельты — runtime
  останавливается до явного рестарта (`/advisor off` → `/advisor on`).

### 4.5 Сессия advisor

Сессия advisor — строка с `kind=advisor` в базе сессий проекта, с id
`<id родительской сессии>-advisor`. Append-only, как у child-run. Запись туда
не входит в историю основного агента и не видна через `recall` основной сессии.
При смене сессии advisor открывается или создаётся заново для новой
родительской сессии.

### 4.6 Доставка заметок в основной агент

Заметка рендерится как user-сообщение с маркером:

```text
<advisory severity="concern" guidance="weigh, don't blindly obey">
note text
</advisory>
```

- `nit`: через `pendingTail` — добавляется к хвосту следующего запроса
  основного агента, не становится отдельным сообщением в истории.
  Реализация: `Agent.InjectTail(note)` — очередь one-shot tail-заметок,
  потребляется в `buildPlan` как `pendingTail`. Если хода нет — заметка
  хранится до следующего `Prompt` и доставляется как первая tail-заметка.
- `concern`/`blocker` при активном ходе: `Agent.Steer(text)` — доставляется
  на границе хода через `drainSteers`.
- `concern`/`blocker` после завершения хода: `Agent.FollowUp(text)` если
  severity >= `continueSeverity`, иначе сохраняется как карточка
  (см. 4.7).

### 4.7 Карточки (сохранённые заметки)

Заметка, которая не доставлена сразу (idle ниже порога, `Abort`,
`immuneTurns`), сохраняется в runtime и доезжает со следующим сообщением
пользователя: при `Prompt` сохранённые карточки prepend'ятся к tail
следующего запроса основного агента. Карточки видны клиенту событием
`advisor_note` (см. 5.2).

## 5. Протокол и команды

### 5.1 Команды

- `advisor` — протоколная команда, `CmdAdvisor = "advisor"`.
  Параметры: `action` (`on`, `off`, `status`), опционально `model` для
  `on` (переопределение на сессию).
- Слэш-команда `/advisor [on|off|status]` в `protocol.SlashCommands`.
  Голый `/advisor` — toggle, как в oh-my-pi.

Ответ `status`:

```json
{
  "enabled": true,
  "model": "review-model",
  "reviewMode": "turn",
  "reviewInterval": 5,
  "state": "running",
  "context": "12400/200000",
  "promptTokens": 11900,
  "completionTokens": 480
}
```

`state`: `running`, `disabled`, `no_model`, `halted`, `quota_paused`
(только если провайдер вернул usage-limit; в первом варианте — `halted`
на повторяющихся ошибках, `quota_paused` не требуется).

### 5.2 События

Новое событие `advisor_note`:

```json
{
  "type": "advisor_note",
  "data": {
    "severity": "concern",
    "note": "...",
    "delivered": "steer"
  }
}
```

`delivered`: `steer`, `follow_up`, `tail`, `card`. Клиент показывает
заметку как карточку ревьюера, не как сообщение пользователя.

Существующие события не меняются. `get_state` не расширяется: статус
advisor — только через `advisor status`.

### 5.3 Клиенты

- Web-клиент: карточка advisor-заметки в потоке, статус в `/advisor status`.
  Включение/выключение — через ту же команду, что и TUI.
- TUI: строка `/advisor` в меню, карточка заметки в потоке. TUI заморожен:
  только чтобы собирался и говорил протоколом, без отдельного UI.
- ACP: advisor не анонсируется в `initialize` (не capability), работает
  только если включён в конфиге. Слэш-команды по ACP не исполняются, как
  и остальные.

## 6. Инварианты

- Advisor не пишет в сессию основного агента напрямую. Единственный путь
  в основной агент — `Steer`/`FollowUp`/`pendingTail`. Своя сессия —
  отдельный файл.
- Advisor не меняет файлы проекта: только read-only инструменты.
- Префикс основного агента не двигается: advisor не входит в его
  системный промпт и не меняет tool-schema основного агента. `advise`
  есть только в реестре advisor'а.
- Ошибка advisor никогда не блокирует основной агент: все вызовы
  провайдера в горутине watcher'а, с отдельным контекстом и бюджетом.
- Дельта строится из `Session.Messages()` после `appendMessage` хода,
  поэтому advisor видит то же, что видит основной агент, включая
  thinking и tool-результаты.

## 7. Тесты

- `internal/advisor/delta_test.go`: рендер дельты, курсор, сброс при
  компакции, фильтрация собственных заметок.
- `internal/advisor/guard_test.go`: нормализация, дедуп, бюджет,
  пустые фразы.
- `internal/advisor/runtime_test.go`: очередь дельт, `reviewInterval`,
  `agent-end` накопление, доставка по severity, иммунитет, ретраи.
- `internal/advisor/advise_test.go`: схема и ack `advise`.
- `internal/config/advisor_test.go`: парсинг секции, клампы, env.
- `internal/core/agent_test.go`: `OnTurnEnd` вызывается после хода,
  `InjectTail` доставляется в `buildPlan`.
- `internal/transport/dispatch_test.go`: `/advisor on|off|status`.
- `internal/prompt/advisorhead_test.go`: слот `ADVISOR.md` глобальный,
  проектный, встроенный fallback.

Все тесты на `provider: fake`, без внешних сервисов.

## 8. Этапы

1. Конфиг и промпт: `internal/config/advisor.go`, `ADVISOR.md`-слот,
   встроенный промпт. Без runtime.
2. Runtime и дельта: `internal/advisor`, хук `OnTurnEnd`, очередь,
   рендер, emission guard.
3. Доставка: `advise`, `Steer`/`FollowUp`/`pendingTail`, карточки,
   иммунитет.
4. Команды и события: `CmdAdvisor`, `/advisor`, `advisor_note`,
   web-клиент карточка.
5. Документация: `docs/CONFIG.md` (ключ `advisor`), `docs/USAGE.md`
   (раздел advisor), `docs/DESIGN.md` (инвариант child-агентов).

## 9. Критерии готовности

- `advisor.enabled: true` с заданной `model` из каталога: advisor
  ревьюит каждый пятый ход по умолчанию (`reviewInterval: 5`), `nit` доезжает в хвост, `blocker` прерывает ход.
- Без `model` или при `enabled: false` сессия работает без advisor,
  без предупреждений при `enabled: false`.
- `/advisor status` показывает модель, состояние и расход токенов.
- Advisor не меняет файлы и не пишет в основную сессию.
- `make lint test` проходит, `gofmt` чист.
