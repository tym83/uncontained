# uncontained

API Kubernetes без контейнеров, на любой операционной системе.
[Установите его](INSTALL.ru.md) на свой компьютер, в любой Kubernetes или в Cozystack.

В Kubernetes 1.37 в качестве альфа-примера входит *generic control plane*
([KEP-4080](https://github.com/kubernetes/enhancements/issues/4080),
`k8s.io/kubernetes/pkg/controlplane/apiserver/samples/generic`): API-сервер
с RBAC, CRD, пространствами имён, секретами, ConfigMap, Lease и событиями,
но без подов, нод и сервисов. На нём построены три компонента uncontained.

- `uncontained-apiserver` — этот пример, дополненный встроенным etcd и
  собственными сертификатами и токенами, так что весь control plane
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

Весь путь от скачивания программ до первой машины описан в [INSTALL.ru.md](INSTALL.ru.md): на
своём компьютере, в любом Kubernetes и в Cozystack. Чтобы попробовать uncontained без
установки, откройте [упражнения](https://tym83.github.io/uncontained/lab/): в них и control
plane, и машины находятся на странице вашего браузера.

```sh
# Control plane: сертификаты, токены и etcd создаются при первом запуске.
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

## Установка в Cozystack

uncontained — это и каталог из четырёх приложений для [Cozystack](https://cozystack.io),
платформы для построения облаков. Администратор подключает его один раз:

```sh
cozypkg tap oci://ghcr.io/tym83/uncontained/catalog:v0.3.1
cozypkg add uncontained.apps
```

После этого тенант заказывает control plane в панели или манифестом:

```yaml
apiVersion: apps.cozystack.io/v1alpha1
kind: Uncontained
metadata:
  name: demo
  namespace: tenant-example
spec:
  host: uncontained.example.org
  linuxMachines: 2
```

В заказ входят control plane, веб-консоль и машины с Linux. Вкладка браузера становится
машиной прямо из консоли:

![Консоль: в кластере две машины с Linux и эта вкладка браузера, в которой работает программа на WebAssembly](docs/img/console.png)

Все шаги описаны в [INSTALL.ru.md](INSTALL.ru.md#в-cozystack), а приложения, их параметры и
сертификаты, которые видят машины, — в [marketplace/README.ru.md](marketplace/README.ru.md).

## Демонстрация

Записи сделаны на стенде, где собраны виртуальные машины в кластере
Cozystack (Debian, FreeBSD, OpenBSD, NetBSD, OmniOS и 9front), MacBook за
NAT и раннеры GitHub с Windows и macOS. Для каждой записи в
[docs/casts](docs/casts) лежат файл `.cast`, анимация `.gif` и текстовый
вывод.

Все записи с описанием в одну строку: [docs/casts](docs/casts/README.ru.md).

#### Всё сразу

| Запись | Что доказывает |
|---|---|
| [00-everything](docs/casts/00-everything.gif) | один стенд, одна запись: ядро без модулей, установка модуля контейнеров и провайдера нод, машины на десяти системах, один Deployment на семи из них, exec в jail и в зону, переезд контейнера и Chrome, удаление модуля при работающих программах |

#### Ступень 1: generic core

| Запись | Что доказывает |
|---|---|
| [r1-01-api-resources](docs/casts/r1-01-api-resources.gif) | generic control plane обслуживает Machine, Program и Run, а подов, нод и сервисов в нём нет |
| [r1-02-gc](docs/casts/r1-02-gc.gif) | штатный сборщик мусора ядра удаляет Run удалённой программы, а агенты останавливают процессы |

#### Ступень 3: любая ОС становится машиной

| Запись | Что доказывает |
|---|---|
| [r3-01-machines](docs/casts/r3-01-machines.gif) | один и тот же агент подключает к control plane девять машин на восьми операционных системах |
| [r3-02-hello](docs/casts/r3-02-hello.gif) | один kubectl apply запускает одну и ту же задачу на каждой ОС |
| [r3-03-platforms](docs/casts/r3-03-platforms.gif) | каждая машина получает лучшую сборку из тех, что может запустить: нативную, если она есть, иначе WebAssembly |
| [r3-04-cross-compile](docs/casts/r3-04-cross-compile.gif) | агент собирается под двенадцать платформ, а по журналу видно, где останавливается сборка штатного API-сервера |

#### Ступень 4: нагрузка переезжает

| Запись | Что доказывает |
|---|---|
| [r4-01-wasm-move](docs/casts/r4-01-wasm-move.gif) | задача на WebAssembly переезжает с Plan 9 на Windows, macOS и illumos и продолжает счёт с контрольной точки |
| [r4-02-reschedule](docs/casts/r4-02-reschedule.gif) | когда ноутбук пропадает, контроллер переносит его Run на FreeBSD, и тот продолжает с последней контрольной точки |

#### Ступень 5: единица работы — приложение

| Запись | Что доказывает |
|---|---|
| [r5-01-chrome](docs/casts/r5-01-chrome.gif) | Google Chrome становится программой, состояние которой — открытые вкладки, и вкладки переезжают с macOS на Windows |
| [r5-02-chrome-android](docs/casts/r5-02-chrome-android.gif) | вкладки переезжают с Linux в Chrome на Android и обратно; на телефоне их читают через отладку по Wi-Fi |

#### Ступень 6: контейнеры — возможность каждой ОС

| Запись | Что доказывает |
|---|---|
| [r6-01-image](docs/casts/r6-01-image.gif) | один индекс образов OCI с нативными вариантами: каждая машина скачивает и запускает вариант для своей ОС |
| [r6-02-portability-matrix](docs/casts/r6-02-portability-matrix.gif) | один и тот же образ работает на каждой ОС стенда, нативно или как WebAssembly |
| [r6-03-container-move](docs/casts/r6-03-container-move.gif) | контейнер сохраняет данные своего тома, переезжая с Linux на FreeBSD, Windows и illumos |
| [r6-04-pods-on-every-os](docs/casts/r6-04-pods-on-every-os.gif) | один образ работает как под на семи системах (containerd на Linux, jail на FreeBSD, процессы на остальных) за одним сервисом |
| [r6-05-illumos-zones](docs/casts/r6-05-illumos-zones.gif) | поды на illumos работают в неглобальных зонах со своими адресами и ограничениями процессора и памяти |

#### Ступень 7: ядро и съёмный модуль

| Запись | Что доказывает |
|---|---|
| [r7-01-core-alone](docs/casts/r7-01-core-alone.gif) | ядро без модулей: ни подов, ни нод, ни сервисов, и мало процессов |
| [r7-02-install-module](docs/casts/r7-02-install-module.gif) | один kubectl apply устанавливает штатный модуль контейнеров за ядром |
| [r7-03-workloads](docs/casts/r7-03-workloads.gif) | немодифицированные kubelet, скедулер, менеджер контроллеров и kubectl работают через ядро |
| [r7-04-remove-module](docs/casts/r7-04-remove-module.gif) | после удаления модуля пропадают поды и сервисы, а ядро и его программы продолжают работать |
| [r7-05-two-modules](docs/casts/r7-05-two-modules.gif) | две реализации API подов рядом: штатный kubelet и unc-node-provider |

#### Портирование

| Запись | Что доказывает |
|---|---|
| [p-01-apiserver-everywhere](docs/casts/p-01-apiserver-everywhere.gif) | control plane со встроенным etcd работает на FreeBSD, OpenBSD, NetBSD и illumos |
| [p-02-plan9-control-plane](docs/casts/p-02-plan9-control-plane.gif) | control plane работает на 9front, и к нему подключаются агенты Linux и Plan 9 |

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
