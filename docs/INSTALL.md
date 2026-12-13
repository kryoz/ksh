# Установка ksh на Linux

Готовых пакетов (deb/rpm) нет: ksh ставится из дистрибутивного архива или сборкой из
исходников. На выходе один статический бинарник, CGO не нужен. Всё, что ksh вызывает
из shell, принадлежит машине, а не сборке: это ставится отдельно и проверяется одной
командой (`ksh doctor`).

## 1. Требования

| Что | Зачем | Как ставится на Linux |
|---|---|---|
| Go 1.27 | сборка | официальный tarball, см. ниже |
| `git` | клон репозитория | `sudo apt-get install -y git` |
| `/bin/sh` | тулза `bash`, `!`, роль todoist | есть в системе, отдельной установки не требует |
| `rg` | `grep`, `find`, список файлов для `@` | обязателен: без него эти тулзы падают |

Дистрибутивный Go отстаёт от актуального на релизы, поэтому удобнее официальный
tarball (архив по архитектуре: `linux-amd64`, `linux-arm64`):

```sh
curl -fsSLO https://go.dev/dl/go1.27.4.linux-amd64.tar.gz
sudo rm -rf /usr/local/go
sudo tar -C /usr/local -xzf go1.27.4.linux-amd64.tar.gz
export PATH=$PATH:/usr/local/go/bin:$HOME/go/bin   # в ~/.bashrc / ~/.zshrc
```

`go.mod` требует `go 1.27.0` и инструмент `go1.27.4` при `GOTOOLCHAIN=auto`: команду go
любой версии от 1.21 можно взять из пакета дистрибутива, нужный тулчейн она скачает
сама. `GOTOOLCHAIN=local` в окружении сборку ломает — он запрещает скачивание.

## 2. Сборка и установка

```sh
git clone <адрес репозитория> ~/src/ksh
cd ~/src/ksh
GOTOOLCHAIN=auto go build -o bin/ksh ./cmd/ksh
install -m 0755 bin/ksh ~/.local/bin/ksh    # каталог должен быть в PATH
```

Тот же путь одной командой — `install.sh` в корне репозитория: он собирает бинарник,
укладывает его в `~/.local/bin` (или в `--prefix DIR`), сверяет контрольную сумму
пакета, раскладывает типовые конфиги в `~/.ksh`, спрашивает про эндпоинт модели и в
конце ставит внешние программы через `ksh doctor --fix`. Root ему не нужен: ставится
один бинарник, системные каталоги скрипт не трогает.

Дистрибутивный архив несёт по бинарнику на платформу в `bin/<os>-<arch>/`
(`linux-amd64`, `darwin-arm64`) и типовые конфиги в `config/` (`models.json`,
`config.json`, `.env.example`), и `install.sh` сам берёт нужное этой машине по
`uname`:

```sh
tar xzf ksh-<ver>-linux-amd64-darwin-arm64.tar.gz
sh ksh-*/install.sh --package ksh-<ver>-linux-amd64-darwin-arm64.tar.gz
KSH_PLATFORM=darwin-arm64 sh ksh-*/install.sh --package ...   # выбрать вручную
```

Полный набор опций:

```sh
sh install.sh                                    # собрать из этого дерева и поставить
sh install.sh --package ksh-<ver>-linux-amd64-darwin-arm64.tar.gz
sh install.sh --url https://.../ksh-<ver>-linux-amd64-darwin-arm64.tar.gz
sh install.sh --sudo                             # префикс доступен только на запись root
sh install.sh --no-deps                          # внешние программы не ставить
sh install.sh --ask                              # спросить про эндпоинт и ключ
sh install.sh --no-ask                           # оставить значения пакета
sh install.sh --config-dir DIR                   # стартовый конфиг в другой каталог
sh install.sh --no-config                        # только бинарник, без ~/.ksh
```

`~/.local/bin` — по умолчанию в PATH в современных дистрибутивах; если его нет,
подойдёт и `/usr/local/bin` через `sudo install`. Короткая альтернатива — `go install
./cmd/ksh`: бинарник попадёт в `$GOBIN`, обычно `~/go/bin`.

Собрать бинарник для другой машины можно с той же машины:

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o ksh-arm64 ./cmd/ksh
```

Проверка установки:

```sh
ksh --help
ksh doctor
```

`ksh doctor` смотрит PATH и `config.json`, ничего не устанавливает и завершается
ошибкой, если обязательная программа так и осталась отсутствовать — на это можно
опереться из setup-скрипта.

## 3. Внешние программы

`ksh doctor --fix` исполняет только то, что не требует административной оболочки
(`go install`, `npm install -g` при записуемом global prefix, `brew install`).
Команды `apt-get`, `dnf`, `pacman` печатаются готовой строкой с `sudo`: ksh не поднимает
себе права и не паркует клиента на запросе пароля.

| Программа | Кто зовёт | Без неё | Строка установки |
|---|---|---|---|
| `rg` | `grep`, `find`, `@` | тулзы падают | `sudo apt-get install -y ripgrep` (dnf: `dnf install -y ripgrep`, pacman: `pacman -S --noconfirm ripgrep`) |
| `rtk` | перекоманда команд и компакция вывода | команды идут как есть | пакета дистрибутива обычно нет: ставьте rtk из его источника и держите в PATH, либо укажите путь `rtk.binary` / `KSH_RTK_BINARY` |
| `gopls` | проверка Go после правки | правка не проверена | `go install golang.org/x/tools/gopls@latest` |
| `pyright-langserver` | проверка Python | то же | `npm install -g pyright` |
| `typescript-language-server` | проверка TS/JS | то же | `npm install -g typescript-language-server typescript` |
| `rust-analyzer` | проверка Rust | то же | `rustup component add rust-analyzer` |
| редактор (`nano` по умолчанию) | `ctrl+g` | помогает `editor.command` | пакет дистрибутива |
| `golangci-lint` | `make lint` | инструмент контрибьютора | `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest` |

Языковые серверы по умолчанию включены, но стартуют только когда команда есть в PATH.
Отсутствующий `rtk` не мешает: команды идут как есть.

`install.sh` в конце прогоняет `ksh doctor --fix`: он исполняет то, что не требует
административной оболочки, а sudo-команды печатает готовой строкой. `--no-deps`
пропускает этот шаг и оставляет один отчёт.

## 4. Настройка

Запрос уйдёт в модель только когда есть каталог моделей: без него первый же промпт
отвечает `no models configured: add models.json`. `install.sh` раскладывает в
`~/.ksh` конфиги из `config/` пакета, на терминале спрашивает про эндпоинт модели
(URL, порт, ключ, движок, vision, размер контекста) и кладёт ключ слепым вводом в
`~/.ksh/.env`, режим 600, наружу он не печатается. Существующие файлы скрипт
оставляет как есть: ниже тот же минимум руками. Минимальный `~/.ksh/models.json`:

```sh
mkdir -p ~/.ksh
cat > ~/.ksh/models.json <<'JSON'
{
  "default": "qwen-flash-next",
  "models": [
    {
      "id": "qwen-flash-next",
      "provider": "strata",
      "baseURL": "http://ai:8000/v1",
      "apiKeyEnv": "KSH_STRATA_API_KEY",
      "contextWindow": 524288,
      "maxOutput": 32768,
      "cacheFormat": "qwen",
      "vision": true
    }
  ]
}
JSON
```

Ключ эндпоинта в файл лучше не писать: `apiKeyEnv` называет переменную окружения, а
`apiKey` принимает и ссылку вида `"$DASHSCOPE_API_KEY"`. Переменные ksh читает из
`~/.ksh/.env` (глобальные) и `.env`, `.envrc` в корне проекта:

```sh
printf 'DASHSCOPE_API_KEY=...\n' > ~/.ksh/.env
chmod 600 ~/.ksh/.env
```

Остальное по желанию и лежит в тех же местах: `~/.ksh/config.json` (секции `rtk`,
`lsp`, `web`, `editor`, ...), слоты промпта `SYSTEM_HEAD.md`, `SYSTEM.md`,
`APPEND_SYSTEM.md`, проектный `.ksh/` — он дополняет глобальный, а не затирает его, —
и `AGENTS.md` в корне проекта. Ключ-по-ключу: `docs/CONFIG.md`.

Проверка каталога:

```sh
ksh models
```

## 5. Запуск

```sh
ksh                                  # TUI в текущем каталоге проекта
ksh --root ~/src/myproject           # проект из другой директории
ksh --continue                       # продолжить последнюю сессию проекта
ksh print -p "text"                  # один запрос, ответ в stdout
ksh analyze                          # аналитика следующего запроса, без отправки
ksh serve                            # то же ядро плюс веб-клиент на 0.0.0.0:8787
```

Веб-сервер печатает в stderr ссылку с токеном: `http://127.0.0.1:8787/?token=...`; другой
адрес задаётся `--http HOST:PORT`.
Токен обязателен, а `bash` веб-клиенту закрыт — он открывается отдельным
`--allow-bash`. Голый `ksh serve` слушает все интерфейсы хоста, то есть сервер виден
в вашей сети; `--http 127.0.0.1:8787` оставляет его только на этой машине.

Сессии лежат в `~/.ksh/sessions/`, по файлу JSONL на разговор, с префиксом имени
проекта.

## 6. Обновление и удаление

```sh
cd ~/src/ksh && git pull && GOTOOLCHAIN=auto go build -o bin/ksh ./cmd/ksh
install -m 0755 bin/ksh ~/.local/bin/ksh
```

Удаление — бинарник плюс настройки, история разговоров живёт в `~/.ksh/sessions` и
удаляется вместе с каталогом:

```sh
rm ~/.local/bin/ksh
rm -rf ~/.ksh        # настройки и сессии; проектные .ksh/ остаются в проектах
```

## 7. Частые отказы

| Симптом | Причина и решение |
|---|---|
| `go: command requires go >= 1.27` | `GOTOOLCHAIN=local` в окружении: снять, `export GOTOOLCHAIN=auto` |
| `no models configured: add models.json` | нет `~/.ksh/models.json` (или проектного `.ksh/models.json`) |
| `grep`/`find` падают, TUI при старте пишет строку в stderr | нет `rg` в PATH |
| `doctor --fix` ничего не поставил | команды `apt-get`/`dnf`/`pacman` требуют sudo и печатаются строкой: исполнить самому |
| `ctrl+g` не открывает редактор | нет `nano`: задать `editor.command` в `config.json` |
| `ksh serve --http` не даёт веб-клиенту shell | так задумано: нужен `--allow-bash` |
| правка не проверена после `replace` | языкового сервера нет в PATH; проверка, которой не было, называется словами, а не «чисто» |
