# uncontained

API Kubernetes без контейнеров, на любой операционной системе.

В Kubernetes 1.37 в качестве альфа-примера входит *generic control plane*
([KEP-4080](https://github.com/kubernetes/enhancements/issues/4080),
`k8s.io/kubernetes/pkg/controlplane/apiserver/samples/generic`): API-сервер
с RBAC, CRD, пространствами имён, секретами, ConfigMap, Lease и событиями,
но без подов, нод и сервисов. На нём построены три компонента uncontained.

- `uncontained-apiserver` — этот пример, дополненный встроенным etcd и
  собственными сертификатами и токенами, так что вся управляющая плоскость
  умещается в один бинарный файл. Внутри него работают оба контроллера,
  которые generic control plane оставляет от kube-controller-manager
  (сборщик мусора и контроллер пространств имён), и контроллер uncontained.
- `uncontained-agent` делает машину участником кластера. Он работает на
  Linux, FreeBSD, OpenBSD, NetBSD, illumos, Windows, macOS, Android, Plan 9
  и во вкладке браузера. Агент не использует client-go, который не
  собирается под Plan 9, а обращается к API через `net/http` и
  `encoding/json`. Все его запросы исходящие, поэтому к кластеру
  подключается и машина за NAT, и телефон в мобильной сети.
- `kubectl-uncontained` — плагин kubectl: выдаёт каждой машине ссылку для
  подключения (и QR-код с ней), переносит Run на другую машину и печатает
  вывод Run.

## API

Группа `uncontained.dev/v1alpha1`:

| Вид | Область | Что это |
|---|---|---|
| `Machine` | кластер | компьютер, на котором работает агент; в статусе — ОС, архитектура, версия, возможности, время последнего сигнала, задержка до API и условие `Ready` |
| `Program` | пространство имён | что запускать: команды для каждой ОС (`variants`), модуль WebAssembly (`wasm`), установленное приложение (`app`) или многоплатформенный образ OCI (`image`); имеющиеся сборки перечисляются в `platforms`. Программа запускается по одному экземпляру на каждой подходящей машине либо в количестве `replicas`, и тогда экземпляры переезжают с пропавших машин |
| `Run` | пространство имён | один экземпляр программы на одной машине: фаза, PID, код выхода, последние строки вывода, контрольная точка и история размещения |

Владелец каждого Run — его Program, поэтому при удалении программы сборщик
мусора удаляет её Run, а агенты останавливают процессы.

Каждая машина сообщает, что она умеет запускать: `exec`, `wasm`,
`app:google-chrome@<версия>`, `container:<ос>/<архитектура>;isolation=<вид>`.
Если у программы несколько сборок, контроллер выдаёт машине лучшую из тех,
которые она способна запустить: сначала нативную, затем сборку в песочнице
или виртуальной машине и только потом сборку под WebAssembly. Полное
описание интерфейсов — в [docs/interfaces.md](docs/interfaces.md).

## Быстрый старт

```sh
# Управляющая плоскость: сертификаты, токены и etcd создаются при первом запуске.
uncontained-apiserver --data-dir ./data --embedded-etcd-dir ./etcd --tls-san cp.example.com
export KUBECONFIG=./data/admin.kubeconfig
kubectl api-resources            # ни подов, ни нод, ни сервисов

# Машина: собственный токен в ссылке для подключения (--qr покажет QR-код).
kubectl uncontained join laptop --server https://cp.example.com:6443 > laptop.join
uncontained-agent -join-file laptop.join   # ссылка не попадает в список процессов

kubectl get machines -o wide
kubectl apply -f examples/hello.yaml
kubectl get runs -o wide
kubectl uncontained output hello-laptop
```

## Перенос работы между машинами

Программа с `replicas` размещается на готовых машинах, подходящих под её
селектор. Если машина не присылает сигналов дольше срока своей аренды
(по умолчанию 40 секунд плюс `--machine-grace`), контроллер переносит её
Run на другую машину. Перенести Run вручную можно командой
`kubectl uncontained move <run> --to <машина>`.

Состояние переезжает вместе с Run только на уровне приложения, через
адаптер состояния. С адаптером `wasm-file` модуль WebAssembly хранит
состояние в файле `/state/checkpoint`: агент сохраняет этот файл в статус
Run каждые `state.intervalSeconds` секунд и в момент переноса, а следующая
машина восстанавливает его перед запуском модуля. С адаптером `chrome-cdp`
агент читает открытые вкладки Google Chrome по протоколу DevTools и
открывает их заново на следующей машине. Это контрольные точки на уровне
приложения, а не живая миграция процесса.

## Демонстрация

Записи сделаны на стенде, где собраны виртуальные машины в кластере
Cozystack (Debian, FreeBSD, OpenBSD, NetBSD, OmniOS и 9front), MacBook за
NAT и раннеры GitHub с Windows и macOS. Для каждой записи в
[docs/casts](docs/casts) лежат файл `.cast`, анимация `.gif` и текстовый
вывод.

| Запись | Что в ней показано |
|---|---|
| [01-api-resources](docs/casts/01-api-resources.gif) | generic control plane: нет ни подов, ни нод, зато есть три новых вида ресурсов |
| [02-machines](docs/casts/02-machines.gif) | девять машин на восьми операционных системах в одной таблице |
| [03-hello](docs/casts/03-hello.gif) | одна программа, и отвечает каждая ОС |
| [04-gc](docs/casts/04-gc.gif) | после удаления программы сборщик мусора удаляет её Run, а агенты останавливают процессы |
| [05-wasm-move](docs/casts/05-wasm-move.gif) | задача на WebAssembly переезжает с Plan 9 на Windows, затем на macOS и illumos и продолжает счёт с того же места |
| [06-reschedule](docs/casts/06-reschedule.gif) | MacBook отключается, и его Run переезжает на FreeBSD, восстановив состояние |
| [07-platforms](docs/casts/07-platforms.gif) | там, где есть нативная сборка, запускается она, на остальных машинах — сборка под WebAssembly |
| [08-cross](docs/casts/08-cross.gif) | агент собирается под 12 платформ; видно, на чём останавливается сборка API-сервера |
| [09-chrome](docs/casts/09-chrome.gif) | Chrome переезжает с macOS на Windows вместе с открытыми вкладками |
| [10-image](docs/casts/10-image.gif) | один образ OCI с пятью нативными сборками: каждая машина запускает свою |
| [10b-chrome-android](docs/casts/10b-chrome-android.gif) | вкладки Chrome переезжают с Linux в Chrome на Android и обратно; на телефоне их читают через отладку по Wi-Fi |

Подробнее: [Android](docs/android.ru.md),
[раннеры GitHub без секретов](docs/github-oidc.md),
[накладные расходы агента](docs/overhead.md),
[кросс-компиляция](docs/cross-compile.md), [стенд](docs/stand.md).

## Сборка

```sh
go build ./cmd/uncontained-agent          # любой GOOS, CGO_ENABLED=0
go build ./cmd/uncontained-apiserver      # компилирует Kubernetes; список ОС — в CI
```

CI собирает агент под все поддерживаемые платформы и записывает, под
какие из них собирается API-сервер. По тегам `v*` публикуются бинарные
файлы, APK для Android и образ `ghcr.io/tym83/uncontained-apiserver`.

## Лицензия

Apache License 2.0, см. [LICENSE](LICENSE).
