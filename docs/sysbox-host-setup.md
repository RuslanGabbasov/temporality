# Подготовка стенда для Sysbox-режима песочниц (Sysbox Host Setup)

Дата: 2026-12-06. Проверено на: Ubuntu 26.04, ядро 6.x, sysbox-ce 0.7.1,
Docker с containerd-бэкендом, sysbox-образ `alpine:3.21` + Docker Engine.

Операторское руководство: как превратить хост в сервер, готовый запускать
песочницы с `runtime_mode = "sysbox"` (системный контейнер с вложенным
Docker Engine). Что такое sysbox-режим и как он устроен внутри платформы —
в ТЗ: [docs/sysbox-sandbox.md](docs/sysbox-sandbox.md). Повседневная
эксплуатация стека — в [docs/runbook.md](docs/runbook.md).

Почему это отдельный документ: Sysbox не ставится «как обычная утилита».
Он меняет способ запуска контейнеров на хосте, требует нескольких
системных настроек и **ломается на новых Ubuntu без одного обязательного
шага с AppArmor** (§5) — симптомы которого неочевидны. Все шаги ниже
пройдены вживую, ошибки приведены дословно.

---

## 1. Требования к серверу

| Требование | Зачем | Проверка |
|---|---|---|
| Linux kernel ≥ 5.12 | Sysbox использует idmapped mounts для изоляции ФС системного контейнера (на более старых ядрах — только Ubuntu + shiftfs) | `uname -r`; желательно увидеть `idmap` в `docker info` (`mountExtensions.idmap.enabled: true`) |
| Поддерживаемый дистрибутив | Sysbox CE распространяется пакетами `.deb`/`.rpm` (Ubuntu 20.04+, Debian, RHEL, Fedora…) | `cat /etc/os-release` |
| systemd | Sysbox устанавливается как системные сервисы (`sysbox`, `sysbox-fs`, `sysbox-mgr`) | `ps -p 1` |
| Unprivileged user namespaces | Системные контейнеры создаются **без** `privileged` | §4 |
| cgroup v2 (unified hierarchy) | Вложенные контейнеры наследуют CPU/RAM/PID-лимиты песочницы | `stat -fc %T /sys/fs/cgroup` → `cgroup2fs` |
| Диск под sandbox root | Образы, volumes и build cache вложенного docker живут в `scratch/` песочниц и удаляются вместе с ними | `df -h ${TEMPORALITY_SANDBOX_ROOT}` |
| Docker Engine на хосте | Внешний Docker управляет жизненным циклом песочниц, Sysbox — только OCI runtime для них | `docker info` |

Ядро и дистрибутив должны быть свежими: мы проверяли связку
«Ubuntu 26.04 + sysbox-ce 0.7.1». На старых связках могут потребоваться
дополнительные шаги (shiftfs), здесь они не описываются.

---

## 2. Установка Sysbox

```bash
# 1. Скачать свежий sysbox-ce с github.com/nestybox/sysbox/releases
#    (имя файла зависит от версии и архитектуры)
uname -m    # x86_64 → amd64-пакет; проверить соответствие
cd /tmp
wget https://github.com/nestybox/sysbox/releases/download/v<VERSION>/sysbox-ce_<VERSION>-0.linux_amd64.deb

# 2. Установить (поднимет сервисы и попытается зарегистрировать runtime)
sudo apt install ./sysbox-ce_<VERSION>-0.linux_amd64.deb

# 3. Проверить сервисы
sudo systemctl status sysbox sysbox-fs sysbox-mgr --no-pager
sysbox-runc --version && sysbox-fs --version && sysbox-mgr --version
```

Все три бинаря должны показывать **одинаковую** версию. Несогласованные
версии после частичного обновления — источник непредсказуемых ошибок
создания контейнеров.

> ⚠️ Установка перезапускает Docker-демон. Контейнеры платформы на это
> время останавливаются и поднимаются по restart-политике compose-стека.
> Проводите вне активных запусков агентов.

### 2.1. Регистрация OCI runtime у Docker

Установщик обычно прописывает runtime сам. Проверка (эта же команда
используется платформой для readiness-проверки режима):

```bash
sudo docker info --format '{{json .Runtimes}}' | grep -o '"sysbox-runc"'
# ожидаем: "sysbox-runc"
```

Если пусто — добавить в `/etc/docker/daemon.json` (сохранив существующие
ключи файла):

```json
{
  "runtimes": {
    "sysbox-runc": {
      "path": "/usr/bin/sysbox-runc"
    }
  }
}
```

```bash
python3 -m json.tool /etc/docker/daemon.json && sudo systemctl restart docker
```

> ⚠️ **Реальный инцидент.** При ручном редактировании `daemon.json` легко
> сломать JSON (пропущенная запятая, лишние скобки вокруг блока) — и
> `systemctl restart docker` уронит Docker целиком, вместе с платформой.
> Всегда прогоняйте `python3 -m json.tool` перед restart. Если Docker уже
> не стартует: `sudo mv /etc/docker/daemon.json /root/ && sudo systemctl
> start docker` — демон поднимется без доп. конфигурации, файл чинится и
> возвращается спокойно.

---

## 3. Системные настройки

```bash
# User namespaces (на Debian может быть выключено по умолчанию)
sudo sysctl kernel.unprivileged_userns_clone=1

# Ubuntu 23.10+: AppArmor по умолчанию ограничивает unprivileged userns
sudo sysctl kernel.apparmor_restrict_unprivileged_userns=0
```

Закрепить, чтобы пережили перезагрузку (`/etc/sysctl.d/99-sysbox.conf`):

```
kernel.unprivileged_userns_clone = 1
kernel.apparmor_restrict_unprivileged_userns = 0
```

---

## 4. Порядок проверки после установки

```bash
# 1. Runtime зарегистрирован
sudo docker info --format '{{json .Runtimes}}' | grep -o '"sysbox-runc"'

# 2. Системный контейнер вообще создаётся (минимальный smoke)
sudo docker run --runtime=sysbox-runc --rm alpine:3.21 true
```

Если шаг 2 падает — **не трогайте платформу**, сначала §5 и §7.

---

## 5. AppArmor и fusermount3 — обязательный шаг на новых Ubuntu

### Симптомы

Создание любого контейнера через `--runtime=sysbox-runc` завершается:

```text
docker: Error response from daemon: failed to create task for container:
failed to create shim task: OCI runtime create failed:
failed to pre-register with sysbox-fs: rpc error: code = Internal
desc = Initialization error for container-id <id>
```

В журнале (`journalctl -u sysbox-fs`) параллельно:

```text
mount helper error: fusermount3: mount failed: Permission denied
Container pre-registration error: unable to initialize fuseServer for
container <id>: FuseServer InitWait error
```

В `dmesg` — настоящая причина:

```text
apparmor="DENIED" operation="mount" class="mount" info="failed mntpnt match"
error=-13 profile="fusermount3" name="/var/lib/sysboxfs/<id>/"
comm="fusermount3" fstype="fuse" srcname="sysboxfs"
```

### Причина

Sysbox-fs эмулирует `/proc` и `/sys` внутри системного контейнера через
FUSE и монтирует файловую систему `sysboxfs` в `/var/lib/sysboxfs/<id>/`.
Новые Ubuntu шлют жёсткий AppArmor-профиль `fusermount3`, который разрешает
FUSE-монтирования только в «типовые» точки — `/var/lib/sysboxfs/**` в них
не входит. Монтирование отклоняется, fuse-сервер не поднимается, и
регистрация контейнера падает.

### Лечение

Быстрое (жалобы в лог, но без блокировки):

```bash
sudo apt install -y apparmor-utils     # если aa-complain отсутствует
sudo aa-complain /etc/apparmor.d/fusermount3
sudo systemctl restart sysbox
sudo docker run --runtime=sysbox-runc --rm alpine:3.21 true   # должно пройти
```

Точечное (после того как smoke прошёл): разрешить только монтирование
sysboxfs, добавив в `/etc/apparmor.d/local/fusermount3` (если основной
профиль инклудит `local/`):

```
mount fstype=fuse options=(rw,nosuid,nodev) sysboxfs -> /var/lib/sysboxfs/**,
```

```bash
sudo apparmor_parser -r /etc/apparmor.d/fusermount3
sudo aa-enforce /etc/apparmor.d/fusermount3
sudo docker run --runtime=sysbox-runc --rm alpine:3.21 true   # снова проверить
```

Если точечное правило не помогает — оставляйте complain/disable: хост и
так выделен под песочницы. Компромисс зафиксировать в этом документе.

> ⚠️ **Проверьте персистентность**: после перезагрузки хоста убедитесь, что
> DENIED не вернулись (`sudo aa-status | grep fusermount3`, повторный smoke
> из §4). Режим complain, выставленный `aa-complain`, должен сохраняться,
> но это проверяется один раз на стенде — и фиксируется здесь.

---

## 6. Образ песочницы sysbox

Вложенный Docker Engine, Docker CLI, Compose plugin и debug-тулкит
(psql, redis-cli, dig, tcpdump, strace…) зашиты в образ песочницы.
Рецепт: `sandbox/Dockerfile.sysbox` (+ зеркальная Go-константа, их
синхронность держат тесты `kernel/sandbox`).

Два способа собрать:

1. **UI (основной)**: создать профиль песочницы с «Режим исполнения» =
   Sysbox и нажать Build. Ядро соберёт образ через host Docker socket и
   запомнит digest в профиле.
2. **Вручную**: `./sandbox/build.sh sysbox` из чекаута репозитория —
   соберёт, верифицирует и напечатает запиненную ссылку
   `temporality-sandbox-sysbox@sha256:…` (для ручных экспериментов).

Состав и соображения по нему — комментарии в `sandbox/Dockerfile.sysbox`.
Точечные добавки (kcat, mosquitto-clients и т.п.) — поле `packages`
профиля, оно дописывает свой слой `apk add`.

> ⚠️ Поле «Dockerfile override» заменяет рецепт **целиком**, включая
> entrypoint, который поднимает вложенный Docker Engine. Для sysbox-профилей
> им пользуются только осознанно (и обязательно сохраняют boot-скрипт из
> рецепта); обычный способ добавить инструменты — `packages`.

---

## 7. Приёмка стенда (smoke)

После сборки образа — в песочнице с sysbox-профилем:

```bash
# 1. Вложенный Engine жив: должны быть Client И Server
docker version
docker compose version

# 2. Стенд из приёмки ТЗ §14.2
docker network create test-network
mkdir -p /scratch/demo && cd /scratch/demo
cat > docker-compose.yml <<'EOF'
services:
  postgres:
    image: postgres:17
    environment:
      POSTGRES_PASSWORD: test
    ports:
      - "5432:5432"
  redis:
    image: redis:7
  app:
    image: nginx:alpine
    ports:
      - "8080:80"
    depends_on:
      - postgres
      - redis
EOF

docker compose up -d && docker compose ps
psql -h 127.0.0.1 -U postgres -c 'select 1'   # клиент уже в образе
docker compose logs app
docker compose down
```

Со стороны платформы: в `GET /v1/setup/status` блок sandbox должен
содержать `sysbox_runtime: "available"` (boot-probe; если статус собран до
установки Sysbox — перезапустить `agent-kernel`).

---

## 8. Эксплуатация и диагностика

| Симптом | Причина | Действие |
|---|---|---|
| Ошибка `sandbox runtime "sysbox" … no "sysbox-runc" OCI runtime registered` при запуске команды | Runtime не зарегистрирован у демона (или демон не перезапущен) | §2.1 |
| `failed to pre-register with sysbox-fs … Initialization error` | AppArmor режет FUSE-монтирование sysboxfs | §5 |
| `inner Docker Engine failed to become ready within 90s` (в хвосте — `docker logs` песочницы) | Вложенный dockerd не стартовал: конфликт портов, нет места, сломанный граф | Смоук вручную (`docker run --runtime=sysbox-runc … sh`), журнал песочницы; бюджет настраивается `KERNEL_SANDBOX_SYSBOX_READY_TIMEOUT` (минуты или duration) |
| `sandbox runtime "sysbox" requested, but the host docker daemon …` | Хост не готов — это **намеренный** отказ без фолбэка в standard (ТЗ §4.1) | Привести хост в порядок; не «чинить» переключением режима |
| Warning `mount source …/scratch/…/.docker should be mounted in one container only` | sysbox-mgr видит, что один граф вложенного docker смонтирован в несколько контейнеров — обычно след повторных неудачных созданий | Если остаётся при одном живом контейнере — пересоздать песочницу; следить, чтобы не рос список id |
| Песочница «жрёт диск» | Образы/volumes/build cache вложенного docker лежат в `scratch/<project>/<run>/.docker` | Удаление песочницы удаляет дерево; ручная уборка — `docs/sandbox-storage.md` |

Полезные команды:

```bash
sudo journalctl -u sysbox-fs -u sysbox-mgr -u sysbox --since '-15 min' --no-pager | tail -50
sudo dmesg | tail -30          # AppArmor DENIED видны только здесь
sudo aa-status | grep fusermount3
```

Ресурсы: внешний контейнер песочницы остаётся единственной точкой
CPU/RAM/PID-лимитов — вложенные контейнеры наследуют его cgroup (ТЗ §7).
Сколько бы памяти ни запросил compose-файл, больше лимита песочницы не
достать. Дисковых квот на `scratch/` нет — действует уборка по возрасту
(`docs/sandbox-storage.md`).

Перезапуски: `systemctl restart docker` останавливает все песочницы;
`systemctl restart sysbox` безопасен для платформы, но убивает регистрацию
живых системных контейнеров — перезапускайте вне активных запусков.

---

## 9. Ограничения и компромиссы

- **Sysbox — не виртуализация.** Все песочницы делят ядро хоста (ТЗ §13).
  Поэтому sysbox-режим включается только на специально подготовленной
  инфраструктуре — этот документ и есть определение «подготовленной».
- **Ослабление AppArmor `fusermount3`** (§5) — осознанный компромисс на
  выделенном хосте. Точечное правило предпочтительнее полного отключения.
- **Изоляция сохраняется**: `privileged`, host socket, host network и host
  PID namespace для sysbox-песочниц запрещены на уровне платформы
  (fail-closed проверки в `kernel/sandbox`); агент получает root только
  внутри собственной системной среды.
- **Версии фиксируются**: sysbox-ce обновляется вручную пакетом; версия
  должна быть одинаковой для `sysbox-runc`/`sysbox-fs`/`sysbox-mgr`.
  Обновления безопасности Sysbox отслеживать (ТЗ §13).
