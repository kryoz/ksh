# Установка ksh

ksh — один статический бинарник, готовых пакетов (deb/rpm) нет. Ставится из
дистрибутивного архива или сборкой из исходников. Всё, что ksh вызывает из
shell, принадлежит машине, а не сборке: это проверяет одна команда,
`ksh doctor`.

## 1. Готовый архив

Архив есть для `linux-amd64` и `darwin-arm64`. Распаковать и запустить
установщик — флаги не нужны, он сам возьмёт бинарник этой машины:

```sh
tar xzf ksh-<ver>-linux-amd64-darwin-arm64.tar.gz
sh ksh-*/install.sh
```

Установщик ставит бинарник в `~/.local/bin`, сверяет контрольную сумму,
раскладывает стартовый конфиг в `~/.ksh` (существующие файлы не трогает),
а скиллы из архива — в `~/.ksh/skills/` (глобальные скиллы для всех проектов,
существующие с тем же именем не перезаписывает); на терминале при первой
установке спрашивает название модели, адрес эндпоинта, ключ, движок, vision
и размер контекста, а в конце запускает `ksh doctor --fix`.
Root не нужен. В конце он печатает команду запуска веб-клиента:
`ksh serve` открывает web GUI на `0.0.0.0:8787` и выводит ссылку с токеном
(`--http 127.0.0.1:8787` оставляет его только на этой машине).

Полезные флаги:

```sh
sh install.sh --prefix DIR        # куда ставить бинарник (по умолчанию ~/.local/bin)
sh install.sh --package FILE      # установить из архива, а не из этого дерева
sh install.sh --url https://...   # скачать архив сначала (только https)
sh install.sh --sudo              # префикс доступен только на запись root
sh install.sh --no-deps           # внешние программы не ставить, только отчёт doctor
sh install.sh --no-config         # только бинарник, без ~/.ksh
sh install.sh --no-ask            # не спрашивать про эндпоинт, оставить значения пакета
```

Полный список: `sh install.sh --help`. Переменные окружения `KSH_PREFIX`,
`KSH_CONFIG_DIR` и `KSH_PLATFORM` делают то же, что `--prefix`,
`--config-dir` и ручной выбор платформы.

Проверка:

```sh
ksh --help
ksh models
ksh doctor
ksh serve                            # web GUI, ссылка с токеном в stderr
```

## 2. Сборка из исходников

Нужны Go 1.27 и `git`. Старый `go` (1.21+) тоже сойдёт: при
`GOTOOLCHAIN=auto` нужный тулчейн скачается сам. `GOTOOLCHAIN=local` в
окружении сборку ломает.

```sh
git clone <адрес репозитория> ~/src/ksh
cd ~/src/ksh
make build
install -m 0755 bin/ksh ~/.local/bin/ksh    # каталог должен быть в PATH
```

Тот же результат одной командой — `sh install.sh` из дерева: соберёт,
поставит и настроит, как в разделе 1.

Бинарник для другой машины:

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o ksh-arm64 ./cmd/ksh
```

Архив для распространения собирает `make dist`: он кросс-компилирует обе
платформы, раскладывает `install.sh`, `config/`, `skills/` и `docs/`, пишет `VERSION`
и `sha256sums.txt` и кладёт результат в `dist/`.

## 3. Внешние программы

Обязательны только `rg` (тулзы `grep`, `find`, список файлов для `@`) и
`/bin/sh`. Остальное опционально: языковые серверы стартуют, только когда
команда есть в PATH, а без `rtk` команды идут как есть.

```sh
ksh doctor        # что есть, чего нет, и готовая строка установки для каждого
ksh doctor --fix  # ставит то, что не требует sudo; sudo-команды печатает строкой
```

| Программа | Зачем | Без неё |
|---|---|---|
| `rg` | `grep`, `find`, `@` | тулзы падают |
| `rtk` | перекоманда команд и компакция вывода | команды идут как есть |
| `gopls` | проверка Go после правки | правка не проверена |
| `pyright-langserver` | проверка Python | то же |
| `typescript-language-server` | проверка TS/JS | то же |
| `rust-analyzer` | проверка Rust | то же |
| `golangci-lint` | `make lint` | только для контрибьюторов |

Путь к `rtk` можно задать в `rtk.binary` или `KSH_RTK_BINARY`.

## 4. Настройка модели

Без каталога моделей первый запрос отвечает `no models configured: add
models.json`. `install.sh` уже положил стартовый `~/.ksh/models.json` и при
первой установке на терминале спросил название модели, полный адрес эндпоинта
(схема, порт и `/v1`, если нужны), ключ, движок, vision и размер контекста;
остальные модели стартового каталога при этом сохраняются. Повторный запуск
`install.sh` существующий `models.json` не перезаписывает: чтобы сменить
эндпоинт, правят файл вручную. Вручную тот же минимум:

```sh
mkdir -p ~/.ksh
cat > ~/.ksh/models.json <<'JSON'
{
  "default": "local",
  "models": [
    {
      "id": "local",
      "provider": "llama.cpp",
      "baseURL": "http://127.0.0.1:8080/v1",
      "contextWindow": 32768,
      "maxOutput": 4096
    }
  ]
}
JSON
```

Ключ в файл лучше не писать: `apiKeyEnv` называет переменную окружения, а
значение лежит в `~/.ksh/.env` (режим 600):

```sh
printf 'KSH_API_KEY=...\n' > ~/.ksh/.env
chmod 600 ~/.ksh/.env
```

Проверка: `ksh models`. Дальше по желанию: `~/.ksh/config.json`, слоты
промпта (`SYSTEM_HEAD.md`, `SYSTEM.md`, `APPEND_SYSTEM.md`), проектный
`.ksh/` (дополняет глобальный) и `AGENTS.md` в корне проекта. Ключ-по-ключу:
`docs/CONFIG.md`.

## 5. Память: эмбеддинги (по желанию)

Память проекта включена по умолчанию и работает без сервера эмбеддингов:
поиск остаётся словарным. Сервер добавляет семантическую ветку. По
умолчанию это TEI (OpenAI-совместимый `POST /v1/embeddings`) на
`http://127.0.0.1:8001`, модель `BAAI/bge-m3` — блок уже лежит в стартовом
`config.json`.

```sh
docker run -p 8001:80 -v $HOME/.cache/tei:/data --pull always \
  ghcr.io/huggingface/text-embeddings-inference:cpu-1.10 --model-id BAAI/bge-m3
```

На `arm64` образ `cpu-arm64-1.10`; с NVIDIA — CUDA-образ и `--gpus all`
(docker; podman пробрасывает карту флагом `--device`). Без контейнеров TEI
ставится одним бинарником — см. upstream-проект.

Проверка и пересборка векторов после запуска сервера:

```sh
curl -s http://127.0.0.1:8001/v1/embeddings \
  -H 'Content-Type: application/json' \
  -d '{"model":"BAAI/bge-m3","input":["ksh"]}' | head -c 200
ksh mem reindex
```

Имя модели в конфиге должно совпадать с `--model-id` сервера. Семантику
выключают `memory.embeddings.enabled: false`, всю память —
`memory.enabled: false`.

## 6. Запуск

```sh
ksh serve                            # веб-клиент на 0.0.0.0:8787
ksh serve --http 127.0.0.1:8787      # только эта машина
ksh serve --allow-bash               # разрешить веб-клиенту shell
ksh serve --paranoid                  # спрашивать окно перед правками и shell
ksh                                  # то же, что ksh serve
ksh print -p "text"                  # один запрос, ответ в stdout
ksh analyze                          # аналитика следующего запроса, без отправки
```

`ksh serve` печатает в stderr ссылку с токеном. Токен обязателен, а `bash`
веб-клиенту закрыт, пока не задан `--allow-bash`. Сессии проекта лежат в одной
базе `~/.ksh/sessions/<проект>-<хэш>.db`; старые по-сессионные файлы всех
проектов переносит `ksh sessions migrate`.

## 7. Обновление и удаление

Из исходников:

```sh
cd ~/src/ksh && git pull && make build
install -m 0755 bin/ksh ~/.local/bin/ksh
```

Из архива — скачать новый и `sh install.sh --package <файл>`; конфиг и
уже установленные скиллы при этом не перезаписываются.

Удаление — бинарник и каталог настроек (в нём же сессии):

```sh
rm ~/.local/bin/ksh
rm -rf ~/.ksh        # настройки и сессии; проектные .ksh/ остаются в проектах
```

## 8. Частые проблемы

| Симптом | Решение |
|---|---|
| `go: command requires go >= 1.27` | В окружении `GOTOOLCHAIN=local`: снять или `export GOTOOLCHAIN=auto` |
| `no models configured: add models.json` | Нет `~/.ksh/models.json` (или проектного `.ksh/models.json`) |
| `grep`/`find` падают | Нет `rg` в PATH: `ksh doctor` назовёт команду установки |
| `doctor --fix` ничего не поставил | `apt-get`/`dnf`/`pacman` требуют sudo и печатаются строкой: исполнить самому |
| Память ищет только по словам, в логе TEI warning о модели | Имя в `memory.embeddings.model` не совпадает с `--model-id` сервера: выровнять |
| `connection refused` к эндпоинту эмбеддингов | TEI не запущен или слушает не тот порт: проверить `curl` из раздела 5 |
