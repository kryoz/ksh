# Индекс ключей настройки

Справочник для тех, кто правит харнес: где ключ читается, что из него получается,
каким переключателем окружения его перекрывают. Пользовательское описание каждого
механизма — в `docs/USAGE.md`, архитектура — в `docs/DESIGN.md`; здесь только адреса и
приоритеты, без пересказа.

Слияние везде одно и то же: `~/.ksh/config.json`, затем `.ksh/config.json` —
проектный дополняет глобальный и перекрывает его по одноимённым ключам.
Кнопка Settings (шестерня) в веб-клиенте открывает панель из `get_config` /
`set_config` с переключателем области: «Глобальные умолчания»
(`~/.ksh/config.json`) и «Этот проект» (`.ksh/config.json`). Панель охватывает
все настраиваемые ключи `config.json`, кроме выбора языка, стиля, модели,
усилия и темы из левой колонки; кнопка advisor включает и выключает ревьюер,
а его настройки лежат в той же панели. Каждое поле показывает значение выбранной
области, унаследованное значение и дефолт; кнопка Reset удаляет ключ из выбранной
области, возвращая наследование. В области проекта `research`, `todoist`,
`advisor` и `permissions` применяются сразу, остальные ключи вступают в силу в
новой сессии или при переключении проекта; глобальные правки всегда вступают в
силу только в новой сессии или при переключении проекта и не меняют состояние
открытого проекта, кроме секции `tasks`: её ключи применяются к работающему
менеджеру сразу, а в области проекта показаны `readOnly`. Ключи с секретами,
путями, эндпоинтами и командами серверов
(`web.apiKey`, `mcp.servers`, `lsp.servers`, `rtk.binary`, `memory.root`,
`embeddings.endpoint`, `skills.dirs` и подобные) в панели не редактируются -
только прямо в файле. Ключ с активным переопределением из переменной окружения
показан как `readOnly` в обеих областях: сначала снимите переопределение.

## Секции `config.json`

| Секция / ключ | Где читается | Что задаёт | Дефолт |
|---|---|---|---|
| `models.json` (`default`, `models[]`) | `internal/config` -> `internal/provider` | каталог и эндпоинты; `provider: fake` — офлайн-прогон; `default` пишет `/model <id> --default` в глобальный файл | записи `id`, `provider`, `baseURL`, `apiKey` (окружение `$NAME`, литерал или `!команда`), `apiKeyEnv`, `contextWindow`, `maxOutput` |
| `models[].name` | списки моделей (web, ACP) | подпись модели в списках; без неё показывается `id`; переключение и `default` работают по `id` | пусто — показывается `id` |
| `models[].vision` | `internal/provider`, `tools/read` | `true` — единственное, по чему модель видит изображения | `false` |
| `models[].reasoning` | `internal/provider` | `true`/`false` — явно включить или выключить рассуждение; `false` гасит усилие и поля рассуждения на проводе, даже если задан `reasoningEffort` | ключа нет — решает `reasoningEffort` и эндпоинт |
| `models[].reasoningEffort` | `internal/provider` | усилие рассуждения модели; словарь `provider.Efforts` | пусто — решает эндпоинт |
| `models[].thinkingFormat` | `internal/provider` | диалект провода уровня рассуждения; пока один — `zai`: объект `thinking` рядом с `reasoning_effort`, без усилия уходит `disabled` | пусто — решает эндпоинт |
| `models[].provider` = `openai-codex` | `internal/provider` | ChatGPT/Codex через Responses API; без `apiKey` вход по `ksh codex-login` (device-code OAuth, грант в `~/.ksh/codex-auth.json`), квоты из `wham/usage` в `/usage` | `https://chatgpt.com/backend-api` |
| `reasoningEffort` | `internal/config`, `core.Agent.SetEffort` | то же усилие для всего проекта; `/effort` пишет этот ключ | пусто |
| `primaryProjectLang` | `internal/config` -> `prompt.Options.PrimaryLang` | шаблон специализации системного промпта; пишет `/lang`, читает компилятор один раз за запуск | ключа нет — авторские слоты без профиля |
| `promptStyle` | `internal/config` -> `prompt.Options.Style` | сценарий правок системного промпта: `restrained` (по умолчанию) или `creative`; пишет `/style` | ключа нет — сценарий `restrained` |
| `lsp` | `internal/lsp`, `internal/app` | `enabled`, серверы, окна диагностик | включено; сервер стартует, только если команда в `PATH` |
| `web` | `internal/web` | `enabled`, `provider`, `baseURL`, `apiKey`, лимиты выдачи и страницы | включено; бэкенда нет, пока не задан `baseURL` |
| `rtk` | `internal/rtk`, `tools/bash` | `enabled`, `binary`, `mode`, компакция вывода, `showRewriteNotices` | включено; `read` остаётся точным, lossy-компакция чтения — по запросу |
| `blackhole` | `internal/blackhole`, `tools/recall` | `enabled`, `recallMaxChars`, `indexEnabled` (FTS5-индекс recall; выключен — поиск в памяти, как раньше) | включено |
| `research` | `internal/child`, `tools/research` | `enabled`, `mode`, `model` (id из `models.json`; пусто — модель родителя), `reasoningEffort` (перекрывает усилие каталога или родителя), `timeoutMs` (стеновый предел одного прогона, `0` снимает), `reportMaxChars`, `prefixSupportMs` | выключено; `timeoutMs`: 600000 (10 мин) |
| `todoist` | `internal/child`, `tools/todo` (`run`) | те же ключи для роли-исполнителя | включено; `timeoutMs`: 1200000 (20 мин) |
| `permissions` | `internal/transport`, `internal/acp` | `allowAll` — все gated-инструменты без вопроса | выключено; `allow_all` в модалке пишет `allowAll: true` в проектный `.ksh/config.json`, проектный перекрывает глобальный |
| `advisor` | `internal/advisor`, `tools/advise` | `enabled`, `model`, `reviewMode` (`turn`/`agent-end`), `reviewInterval` (по умолчанию `5`), `continueSeverity` (`blocker` по умолчанию), `immuneTurns`, `maxNotesPerUpdate`, `budgetRequests`, `reasoningEffort` (усилие только для advisor-модели, перекрывает запись каталога) | выключено; кнопка в tools-main и `/advisor on\|off` пишут `enabled` в проектный `config.json`; только веб-клиент, ACP не отдаёт |
| `mcp` | `internal/mcp`, `internal/app` | `enabled`, серверы (`command`, `args`, `env`, `gate`, `tools`), `timeouts`, `maxResultBytes` | включено; сервер стартует, только когда объявлен и его `gate` прошёл |
| `memory` | `internal/memory`, `tools/memory_search`, `tools/memory_get`, `tools/memory_propose` | `enabled`, `root`, `recall.mode`, `recall.budgetTokens`, `recall.maxHits`, `recall.minScore`, `recall.sessionBudgetTokens`, `recall.staticFullMaxTokens`, `recall.timeoutMs`, `gate.claimMaxChars`, `gate.requireExistingSourcePath`, `gate.minCyrillicShare`, `write.mode`, `write.maxProposalsPerSession`, `write.maxCaptureOnCompaction`, `write.maxImportPerRun`, `write.updateMinScore`, `consolidate.model`, `consolidate.triggerInboxSize`, `consolidate.timeoutMs`, `embeddings.enabled`, `embeddings.endpoint`, `embeddings.model`, `embeddings.timeoutMs`, `embeddings.batch`, `metrics.enabled`, `metrics.listen`, `metrics.textfilePath`, `metrics.projectLabel`, `metrics.gaugeRefreshSec` | включено; каталог `.ksh/memory` создаётся при первом запуске, `enabled: false` выключает память и её инструменты |
| `skills` | `internal/skills`, `internal/app` | `enabled`, `dirs` (дополнительные корни навыков); каталог `SKILL.md` входит в заметку слоя `tooling` один раз на сессию | включено; корни `.ksh/skills` проекта и `~/.ksh/skills` установки |
| `tasks` | `internal/config`, `internal/taskmgr` | `enabled`, `maxWorkers` (>= 1), `pauseReservationMs` (>= 0); только глобальный `~/.ksh/config.json`, применяется сразу | выключено; `maxWorkers`: 2, `pauseReservationMs`: 900000 (15 мин) |
## Файлы окружения

Читает `internal/config/env.go`: `internal/app` (`buildProject` при старте и при
переключении проекта).

| Файл | Что задаёт |
|---|---|
| `~/.ksh/.env` | глобальные переменные: ключи эндпоинтов, переключатели режимов |
| `.env` в корне проекта | переменные проекта, перекрывают глобальные |
| `.envrc` в корне проекта | файл direnv, читается последним: перекрывает `.env` |

Порядок применения — глобальный файл, проектный `.env`, проектный `.envrc`: последний
задаёт значение. Ключ, уже экспортированный shell, сохраняет своё значение: файл
заполняет то, чего нет. Формат — `KEY=value` с префиксом `export`, кавычками,
эскейпами `\n`, `\t`, `\r`, `\"`, `\$`, раскрытием `$NAME`, комментарием с `#`;
строки, которые не являются присваиваниями, пропускаются. Файлы читаются до секций
`config.json`: переключатели окружения и `apiKeyEnv` должны видеть ключи проекта.
При переключении проекта ключи оставленного проекта снимаются (`EnvSet.Clear`), при
отказе переключения возвращаются (`EnvSet.Restore`). Значения никуда не печатаются.

## Переключатели окружения

| Переменная | Что двигает |
|---|---|
| `KSH_RTK_ENABLED`, `KSH_RTK_MODE`, `KSH_RTK_BINARY` | оптимизатор rtk: вкл/выкл, режим, путь к бинарю |
| `KSH_BLACKHOLE_ENABLED`, `KSH_BLACKHOLE_RECALL_MAX_CHARS`, `KSH_BLACKHOLE_INDEX_ENABLED` | компакция истории, бюджет ответа `recall`, FTS5-индекс recall |
| `KSH_RESEARCH_ENABLED`, `KSH_RESEARCH_MODE` | роль research (поставляется выключенной) |
| `KSH_TODOIST_ENABLED` | роль todoist |
| `KSH_ADVISOR_ENABLED`, `KSH_ADVISOR_MODEL` | фоновый ревьюер advisor |
| `KSH_MCP_ENABLED` | MCP-серверы проекта |
| `KSH_SKILLS_ENABLED` | каталог навыков проекта и заметка о них |

## Файлы промпта

| Файл | Роль |
|---|---|
| `~/.ksh/SYSTEM_HEAD.md`, `.ksh/SYSTEM_HEAD.md` | заменяет встроенный `prompt.DefaultSystemHead` целиком |
| `~/.ksh/SYSTEM.md`, `.ksh/SYSTEM.md` | встроенного текста нет; сюда добавляется слой профиля специализации |
| `~/.ksh/APPEND_SYSTEM.md`, `.ksh/APPEND_SYSTEM.md` | заменяет встроенный `prompt.DefaultAppendSystem` (embed `defaultappend.md`) целиком |
| `AGENTS.md` в корне проекта | контекстный файл проекта: данные, не слот, шаблон на него не запускается |
| `RESEARCH.md`, `TODOIST.md` на любой области | головы ролей дочерних прогонов, заменяют встроенный текст целиком |

Проектные файлы слотов дополняют глобальные, а не заменяют их. Неразрешённый
`{{ var }}` — ошибка компиляции промпта: запрос блокируется до правил аналитики.
Шаблон знает только `cwd`, `date`, `time`, `datetime`.

## Прочее

- `internal/probe` — черновик для предпросмотра промпта, не поставляемая команда.
- `bash` ограничивает команду 30 секундами, когда модель не прислала таймаут;
  `timeout_seconds` поднимает предел до часа.
- Пороги правил аналитики — именованные константы `internal/analysis/rules.go`.
- Путь чтения памяти: `memory.recall.mode` по умолчанию `static_full` — ядро и
  все свежие активные записи едут в системном промпте снимком на сессию, блок
  каждого хода пуст, поиска на ходу нет. `memory.recall.staticFullMaxTokens`
  (6000) — предел снимка;
  выше него в системном промпте остаётся только ядро, а
  читает память инструмент `memory_search` (tool-only, без инъекций в хвост).
  Устаревшие записи в снимок не попадают и доступны через `memory_search` с
  актуальной пометкой. `delta` — явный opt-in на старую пер-ходовую инъекцию
  дельты: `memory.recall.budgetTokens` (1000), `memory.recall.maxHits` (5),
  `memory.recall.minScore` (0, порог bm25, `0` отключает), `sessionBudgetTokens`
  (6000, потолок за сессию). Компакшен сбрасывает состояние дельты.
- Метрики памяти: `memory.metrics.enabled` (по умолчанию выключено) включает
  экспорт. `memory.metrics.listen` — адрес эндпоинта `/metrics`; пусто выключает
  HTTP и оставляет только файл. `memory.metrics.textfilePath` — каталог или файл
  `agentmem.prom` для textfile collector; пусто выключает файл.
  `memory.metrics.projectLabel` — значение единственной метки `project`, `auto`
  (по умолчанию) берёт имя репозитория. `memory.metrics.gaugeRefreshSec` — как
  часто читается срез состояния; скрейп отдаёт закэшированное значение.
  Экспорт пишется своими руками: харнес не тянет клиент Prometheus.
- Консолидатор памяти: `memory.consolidate.model` — идентификатор малой модели
  из `models.json`; пусто (по умолчанию) — все прогоны, ручные и автоматические,
  идут на модель проекта по умолчанию. Консолидатор читает inbox и оставляет в
  записях подсказку `suggestion` (действие, цель, причина); решение остаётся за
  человеком: `ksh mem consolidate` или действие `consolidate` ревью. Проход по
  уже принятым заметкам — `ksh mem consolidate --notes` (действие
  `consolidate_notes`): дубли и устаревшие заметки получают подсказку
  `keep`/`merge_into`/`supersede`/`archive`, применение — `ksh mem
  apply-suggestion <id>` (действие `apply_suggestion`).
  `memory.consolidate.triggerInboxSize` (7) — размер inbox, при котором смена
  сессии или проекта запускает консолидацию сама;
  `memory.consolidate.timeoutMs` (30000) ограничивает один вызов модели.
- Автозахват при компакшене: `/compact` после свёртки истории один раз вызывает
  модель текущей сессии, а не модель проекта; при её отсутствии — `memory.consolidate.model`,
  а при пустом ключе — модель проекта по умолчанию. Прошедшие Gate предложения (не более
  `memory.write.maxCaptureOnCompaction`, по умолчанию 10) попадают в inbox как
  обычные предложения агента.
- Импорт wiki: `ksh mem import [dir]` читает страницы LLM-wiki проекта (по
  умолчанию `.llm-wiki`; каталоги `meta`, `raw`, `outputs`, `templates` и
  скрытые пропускаются, как и навигация `index.md`, `log.md`, `WIKI_SCHEMA.md`
  и страницы-наблюдения с `status: observation`), той же малой моделью
  (`memory.consolidate.model`; если та не настроена, импорт идёт на модели
  проекта по умолчанию из `models.json`) составляет черновики записей и
  проводит каждый через Gate в inbox - даже в
  проекте с `write.mode: direct` импорт идёт на ревью, а не в notes. Запись
  может ссылаться только на страницу, которую прогон прочитал, но сами пути
  wiki в запись не попадают: страницы пользователь удаляет после импорта, и
  пути служат только проверкой происхождения. Страницы батча,
  ответ модели для которого не разобрался, остаются непрочитанными и видны в
  сводке.
  `memory.write.maxImportPerRun` (по умолчанию 40, `0` снимает предел) —
  потолок записей одного прогона; бюджет сессии он не расходует. Повторный
  прогон безопасен: неизменённая страница даёт дубль (noop), изменившаяся —
  обновление с `update_of` на ревью.
  `memory.write.updateMinScore` (по умолчанию 0.85) — порог косинусной
  близости, при котором акцепт записи из inbox (`promote`) вместо новой
  записи помечает похожую заметку superseded и пишет новую с `supersedes`;
  поиск идёт по векторному каналу, без эмбеддингов акцепт ведёт себя как
  раньше, `0` выключает механизм.
- Эмбеддинги: `memory.embeddings.enabled` (по умолчанию включено) включает
  гибридный поиск — bm25 сливается с векторным каналом через reciprocal rank.
  `memory.embeddings.endpoint` (по умолчанию `http://127.0.0.1:8001`) — адрес
  OpenAI-совместимого сервиса `/v1/embeddings`; движок по умолчанию — TEI
  (text-embeddings-inference), как его поднять под свою систему — `docs/INSTALL.md`,
  раздел 5. `memory.embeddings.model` (по умолчанию `bge-m3`) — имя модели,
  которое сервис отдаёт: ksh ключует им набор векторов, TEI на несовпадение
  пишет warning. Векторы хранятся в индексе и пересобираются `mem reindex`;
  смена модели сбрасывает набор.
  `memory.embeddings.timeoutMs` (2000) ограничивает вызов: недоступный сервис
  оставляет поиск по словам. `memory.embeddings.batch` (32) — сколько текстов
  уходит в одном запросе; он не больше `--max-client-batch-size` сервера (32), и
  длинные батчи упираются в `--payload-limit` сервера (2 МБ).
- Реальные внешние сервисы в тестах не участвуют: тесты идут на `provider: fake`.
