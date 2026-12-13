# Индекс ключей настройки

Справочник для тех, кто правит харнес: где ключ читается, что из него получается,
каким переключателем окружения его перекрывают. Пользовательское описание каждого
механизма — в `README.md`, архитектура — в `docs/DESIGN.md`; здесь только адреса и
приоритеты, без пересказа.

Слияние везде одно и то же: `~/.ksh/config.json`, затем `.ksh/config.json` —
проектный дополняет глобальный и перекрывает его по одноимённым ключам.

## Секции `config.json`

| Секция / ключ | Где читается | Что задаёт | Дефолт |
|---|---|---|---|
| `models.json` (`default`, `models[]`) | `internal/config` -> `internal/provider` | каталог и эндпоинты; `provider: fake` — офлайн-прогон; `default` пишет `/model <id> --default` в глобальный файл | записи `id`, `provider`, `baseURL`, `apiKey`, `contextWindow`, `maxOutput`, `cacheFormat` |
| `models[].vision` | `internal/provider`, `tools/read` | `true` — единственное, по чему модель видит изображения | `false` |
| `models[].reasoningEffort` | `internal/provider` | усилие рассуждения модели; словарь `provider.Efforts` | пусто — решает эндпоинт |
| `reasoningEffort` | `internal/config`, `core.Agent.SetEffort` | то же усилие для всего проекта; `/effort` пишет этот ключ | пусто |
| `primaryProjectLang` | `internal/config` -> `prompt.Options.PrimaryLang` | язык-шаблон системного промпта; пишут `/detect-lang` и `/lang`, читает компилятор один раз за запуск | ключа нет — авторские слоты без профиля |
| `lsp` | `internal/lsp`, `internal/app` | `enabled`, серверы, окна диагностик | включено; сервер стартует, только если команда в `PATH` |
| `web` | `internal/web` | `enabled`, `provider`, `baseURL`, `apiKey`, лимиты выдачи и страницы | включено; бэкенда нет, пока не задан `baseURL` |
| `rtk` | `internal/rtk`, `tools/bash` | `enabled`, `binary`, `mode`, компакция вывода, `showRewriteNotices` | включено; `read` остаётся точным, lossy-компакция чтения — по запросу |
| `blackhole` | `internal/blackhole`, `tools/recall` | `enabled`, `recallMaxChars` | включено |
| `research` | `internal/child`, `tools/research` | `enabled`, `budgetRequests`, `reportMaxChars`, `prefixSupportMs` | выключено |
| `todoist` | `internal/child`, `tools/todo` (`run`) | те же ключи для роли-исполнителя | включено |
| `mcp` | `internal/mcp`, `internal/app` | `enabled`, серверы (`command`, `args`, `env`, `gate`, `tools`), `timeouts`, `maxResultBytes` | включено; сервер стартует, только когда объявлен и его `gate` прошёл |
| `editor.command` | `internal/app` (редактор `ctrl+g`) | внешний редактор, строка читается как команда с флагами | `nano` |

## Файлы окружения

Читает `internal/config/env.go`: `internal/app` (`buildProject` при старте и при
переключении проекта) и `cmd/ksh` (клиенту нужны `VISUAL`/`EDITOR`).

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
| `KSH_BLACKHOLE_ENABLED`, `KSH_BLACKHOLE_RECALL_MAX_CHARS` | компакция истории и бюджет ответа `recall` |
| `KSH_RESEARCH_ENABLED`, `KSH_RESEARCH_MODE` | роль research (поставляется выключенной) |
| `KSH_TODOIST_ENABLED` | роль todoist |
| `KSH_MCP_ENABLED` | MCP-серверы проекта |
| `VISUAL`, `EDITOR` | редактор, когда его не задала секция `editor` |

## Файлы промпта

| Файл | Роль |
|---|---|
| `~/.ksh/SYSTEM_HEAD.md`, `.ksh/SYSTEM_HEAD.md` | заменяет встроенный `prompt.DefaultSystemHead` целиком |
| `~/.ksh/SYSTEM.md`, `.ksh/SYSTEM.md` | встроенного текста нет; сюда добавляется слой профиля языка |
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
- Реальные внешние сервисы в тестах не участвуют: тесты идут на `provider: fake`.
