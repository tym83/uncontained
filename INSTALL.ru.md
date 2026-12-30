# Установка uncontained

*English version: [INSTALL.md](INSTALL.md)*

uncontained — это API Kubernetes, участники которого — обычные компьютеры. Вместо
нод и подов в нём есть машины (Machine), программы (Program) и их запуски (Run),
поэтому в одном кластере могут оказаться ноутбук, сервер с FreeBSD, телефон и
вкладка браузера. Эта страница рассказывает, как установить uncontained и
подключить первые машины. Что он умеет дальше, описано в [README](README.ru.md).

## Что вы получите

- **Uncontained** — control plane с веб-консолью и столько машин с Linux, сколько
  вы попросите. Остальные компьютеры подключаются по ссылке.
- **Uncontained Handbook** — эта документация в виде сайта.
- **Uncontained Lab** — пять упражнений в браузере. И control plane, и машины
  находятся на самой странице, поэтому заранее ничего устанавливать не нужно.
- **Uncontained Workbench** — все три приложения одним заказом.

| | Cozystack | Любой Kubernetes | Ваш компьютер |
|---|---|---|---|
| Uncontained | да | да | да, это [две программы](#на-вашем-компьютере) |
| Handbook | да | да | читайте на [GitHub Pages](https://tym83.github.io/uncontained/handbook/) |
| Lab | да | да | откройте на [GitHub Pages](https://tym83.github.io/uncontained/lab/) |
| Workbench | да | нет: он заказывает свои части из каталога Cozystack, поэтому установите их по одной | нет |

Control plane — это один непривилегированный под. Со значениями по умолчанию он
запрашивает 60m CPU и 416 МиБ памяти, а каждая машина с Linux — ещё 15m и 48 МиБ.
Без нагрузки control plane занимает около 230 МиБ. Диск ему не нужен, если вы не
[дадите ему том](#как-сохранить-данные).

## В Cozystack

### Что понадобится

- Cozystack 1.7.1 или новее. Это первая версия, в которой `cozypkg`
  проверяет подпись каталога.
- Для первого шага нужны права администратора кластера Cozystack. Дальше тенанты
  заказывают приложения сами, с kubeconfig тенанта или с ролью `super-admin` в
  нём. Роли `admin` доступны только приложения из состава Cozystack.
- На компьютере администратора нужны `cozypkg`, `helm`,
  [программа `flux`](https://fluxcd.io/flux/installation/#install-the-flux-cli), с
  помощью которой `cozypkg` скачивает каталоги, и
  [`cosign`](https://docs.sigstore.dev/cosign/system_config/installation/), с
  помощью которой он проверяет их подпись.

KubeVirt и кластер Kubernetes в тенанте не нужны.

### Где взять cozypkg

`cozypkg` приложен к релизам Cozystack. В Linux:

```sh
cozystack=v1.8.1
file=cozypkg-linux-amd64.tar.gz   # or cozypkg-linux-arm64.tar.gz
curl -fsSLO "https://github.com/cozystack/cozystack/releases/download/$cozystack/$file"
curl -fsSLO "https://github.com/cozystack/cozystack/releases/download/$cozystack/cozypkg-checksums.txt"
sha256sum --check --ignore-missing cozypkg-checksums.txt
tar -xzf "$file" cozypkg
sudo install -m 0755 cozypkg /usr/local/bin/
```

Для macOS возьмите файл `cozypkg-darwin-arm64.tar.gz` (на Mac с процессором Intel —
`-amd64`), а контрольную сумму проверьте командой
`shasum -a 256 --check --ignore-missing cozypkg-checksums.txt`.

### Подключить каталог

Администратор делает это один раз:

```sh
cozypkg tap oci://ghcr.io/tym83/uncontained/catalog:v0.3.0 \
  --certificate-identity https://github.com/tym83/uncontained/.github/workflows/publish.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

`tap` проверяет подпись и подключает каталог, но ничего не устанавливает. Чтобы
добавить четыре приложения в меню тенантов, создайте объект `Package`:

```bash
kubectl apply -f - <<EOF
apiVersion: cozystack.io/v1alpha1
kind: Package
metadata:
  name: uncontained.apps
spec:
  variant: default
EOF
```

Команда `cozypkg add uncontained.apps` создаёт такой же объект, но спрашивает
вариант в терминале. Он один, поэтому нажмите Enter:

```
PackageSource: uncontained.apps
Available variants:
  1. default
Select variant [1]:
```

`cozypkg` 1.8.1 может спросить и о пакетах самой платформы, которые этому каталогу не нужны, например о `cozystack.keycloak`, и по нажатию Enter установит их. Если вы увидели такой вопрос, нажмите Ctrl-C: до последнего ответа ничего не создаётся. С манифестом `Package` вопросов не будет.

Каталог подключён, когда выводятся эти четыре строки:

```console
$ kubectl get applicationdefinitions -o name | grep uncontained
applicationdefinition.cozystack.io/uncontained
applicationdefinition.cozystack.io/uncontained-handbook
applicationdefinition.cozystack.io/uncontained-lab
applicationdefinition.cozystack.io/uncontained-workbench
```

После этого API-сервер Cozystack перезапускается, чтобы узнать о новых видах объектов; это занимает до трёх минут. Пока он не закончил, заказ может получить ответ `no matches for kind`. Дождитесь окончания:

```bash
until kubectl api-resources --api-group=apps.cozystack.io 2>/dev/null | grep uncontained; do sleep 5; done
kubectl -n cozy-system rollout status deployment/cozystack-api
```

### Заказать приложение в тенанте

Откройте в панели маркетплейс вашего тенанта, найдите **Uncontained** в категории
**Infrastructure Research**, дайте ему имя и нажмите **Deploy**. То же самое
манифестом:

```sh
kubectl apply -f - <<'YAML'
apiVersion: apps.cozystack.io/v1alpha1
kind: Uncontained
metadata:
  name: demo
  namespace: tenant-example
spec:
  host: uncontained.example.org   # a name that leads to the ingress of your tenant
  linuxMachines: 2
YAML
```

Всё, что относится к этому заказу, называется `uncontained-demo`: сначала тип
приложения, затем имя, которое вы ему дали. Приложение готово, когда готов его под:

```sh
kubectl -n tenant-example rollout status deployment/uncontained-demo
```

Теперь откройте `https://uncontained.example.org`. Консоль попросит токен. Он лежит
в ключе `token` секрета `uncontained-demo-admin-kubeconfig`. Этот секрет виден в
панели вместе с приложением, а в терминале его выводит kubectl:

```sh
kubectl -n tenant-example get tenantsecret uncontained-demo-admin-kubeconfig \
  -o go-template='{{.data.token | base64decode}}'
```

В том же секрете, в ключе `admin.conf`, есть kubeconfig:

```sh
kubectl -n tenant-example get tenantsecret uncontained-demo-admin-kubeconfig \
  -o go-template='{{index .data "admin.conf" | base64decode}}' > uncontained.kubeconfig
kubectl --kubeconfig uncontained.kubeconfig get machines
```

Без `host` у приложения есть только сервис. Тогда подключайтесь к нему
[через port-forward](#в-любом-kubernetes); для этого нужны права администратора платформы.

### Обновить и удалить

Чтобы обновить каталог, выполните `tap` с новой версией. Пока вы этого не сделали,
каталог остаётся на той версии, которую подключили. Заказанные приложения
обновляются на месте, и control plane запускается в новом поде. Сначала прочитайте,
[что при этом происходит с данными](#как-сохранить-данные).

Чтобы удалить заказанное приложение, удалите его в панели или командой
`kubectl -n tenant-example delete uncontained demo`. Вместе с ним удаляются его ключи
и том. Останется секрет `uncontained-demo-tls`, в котором cert-manager хранит
сертификат для `host`: его возьмёт новый заказ с тем же именем. Агенты на других
компьютерах продолжат попытки подключиться, пока вы их не остановите.

Прежде чем убирать каталог, удалите заказанные приложения: без него ими уже ничто не
управляет. Затем выполните:

```sh
cozypkg del uncontained.apps
cozypkg untap uncontained.apps
```

## В любом Kubernetes

Те же чарты опубликованы для Helm. Объектов уровня кластера они не создают, а их поды
соответствуют стандарту безопасности подов `restricted`.

```sh
helm install uncontained oci://ghcr.io/tym83/uncontained/charts/uncontained --version 0.3.0 \
  --namespace uncontained --create-namespace --wait
```

Откройте доступ и возьмите kubeconfig для него. Этот kubeconfig доверяет сертификату,
который control plane выпустил себе сам:

```sh
kubectl -n uncontained port-forward service/uncontained 8443:443 &
kubectl -n uncontained get secret uncontained-admin-kubeconfig \
  -o go-template='{{index .data "admin.svc" | base64decode}}' > uncontained.kubeconfig
kubectl --kubeconfig uncontained.kubeconfig config set-cluster uncontained --server https://127.0.0.1:8443
```

```console
$ kubectl --kubeconfig uncontained.kubeconfig get machines
NAME      OS      ARCH    READY   RTT-MS   AGE
linux-0   linux   amd64   True    4        21s
linux-1   linux   amd64   True    4        20s
```

Консоль открывается по адресу <https://127.0.0.1:8443>. Браузер не знает этого
сертификата и предупредит вас об этом.

Компьютерам вне кластера нужен адрес, до которого они могут достучаться. Дать его
можно двумя способами:

- **Через ingress**, с сертификатом, которому доверяют все. Этот способ подходит для
  телефонов и вкладок браузера. Команда написана для ingress-nginx и cert-manager:

  ```sh
  helm upgrade uncontained oci://ghcr.io/tym83/uncontained/charts/uncontained --version 0.3.0 \
    --namespace uncontained --reuse-values \
    --set host=uncontained.example.org,ingressClassName=nginx,_cluster.issuer-name=letsencrypt-prod
  ```

  `_cluster.issuer-name` — это имя вашего ClusterIssuer.
- **Через балансировщик нагрузки**. Тогда машины видят сертификат самого control
  plane. Ссылки для подключения содержат его удостоверяющий сертификат (CA), поэтому
  на машины ничего устанавливать не нужно. Укажите `external=true` и
  `address=192.0.2.10` — адрес или DNS-имя балансировщика, которое должно быть в
  сертификате.

Упражнения и справочник — тоже чарты:

```sh
helm install uncontained-lab oci://ghcr.io/tym83/uncontained/charts/uncontained-lab --version 0.3.0 --namespace uncontained --wait
helm install uncontained-handbook oci://ghcr.io/tym83/uncontained/charts/uncontained-handbook --version 0.3.0 --namespace uncontained --wait
kubectl -n uncontained port-forward service/uncontained-lab 8080:80
```

После этого упражнения открываются по адресу <http://127.0.0.1:8080/lab/>. Оба чарта
тоже принимают `host`, `ingressClassName` и `_cluster.issuer-name`.

Команда `helm uninstall uncontained uncontained-lab uncontained-handbook --namespace uncontained`
удаляет всё, включая том. Остаётся только секрет `uncontained-tls`, который
cert-manager создаёт для `host`.

### Как сохранить данные

Удостоверяющий центр и токен администратора хранятся в секрете, поэтому ваш kubeconfig
работает, пока существует приложение. Машины, программы, их запуски и токены из ссылок
для подключения лежат в etcd внутри пода. Без тома они теряются каждый раз, когда под
заменяется: при обновлении, при изменении параметра или при отказе ноды. Машины с
Linux, которые создало приложение, подключатся снова сами, а всем остальным нужна новая
ссылка.

Чтобы сохранить данные, при установке укажите класс хранения. В Cozystack это параметр
`storageClass: replicated` в заказе, а в Helm — `--set storageClass=standard` с тем
именем, которое показывает `kubectl get storageclass`. Если добавить том позже, он будет
пустым.

## На вашем компьютере

Control plane — это одна программа с etcd внутри. Ни Kubernetes, ни права root ей не
нужны. Есть сборки для Linux, FreeBSD, OpenBSD, NetBSD и illumos. Команды ниже
проверены в Linux:

```sh
version=v0.3.0
base=https://github.com/tym83/uncontained/releases/download/$version
for program in uncontained-apiserver uncontained-agent kubectl-uncontained; do
  curl -fsSLO "$base/$program-linux-amd64"
done
curl -fsSLO "$base/SHA256SUMS"
sha256sum --check --ignore-missing SHA256SUMS
for program in uncontained-apiserver uncontained-agent kubectl-uncontained; do
  sudo install -m 0755 "$program-linux-amd64" "/usr/local/bin/$program"
done
```

Запустите control plane. В `--tls-san` через запятую перечисляют имена и адреса, по
которым к этому компьютеру обращаются другие машины:

```sh
uncontained-apiserver --data-dir data --embedded-etcd-dir etcd --tls-san 192.0.2.10
```

В другом терминале, в том же каталоге:

```sh
export KUBECONFIG=$PWD/data/admin.kubeconfig
kubectl wait --for=create namespace/uncontained-system --timeout=60s
kubectl get machines
```

Плагин работает потому, что kubectl ищет в `PATH` программы с именами вида `kubectl-…`.
Чтобы всё удалить, остановите программы и удалите каталоги `data` и `etcd`.

Для macOS и Windows есть агент и плагин, но сборки control plane нет. Запустите его в
контейнере:

```sh
docker run -d --name uncontained -p 6443:6443 -v uncontained-data:/data \
  ghcr.io/tym83/uncontained-apiserver:v0.3.0 --tls-san 192.0.2.10
docker cp uncontained:/data/pki/admin.kubeconfig .
```

## Подключить машины

Машина подключается по ссылке. В ней есть адрес control plane, его CA, если он нужен, и
токен для этой единственной машины. Создайте ссылку там, где у вас есть kubeconfig и
плагин, или в консоли:

```sh
kubectl uncontained join laptop --server https://192.0.2.10:6443 > laptop.join
```

`--server` — адрес, которым будет пользоваться машина. Если он совпадает с адресом в
вашем kubeconfig, этот параметр можно не указывать. Ссылка даёт такой же доступ, как
пароль, поэтому передавайте файл так же осторожно, как закрытый ключ. На самой машине:

```sh
uncontained-agent -join-file laptop.join
```

```console
2026/12/30 08:19:51 uncontained-agent v0.2.0 on linux/amd64, machine laptop, server https://uncontained-own:6443
2026/12/30 08:19:51 machine laptop registered: linux/amd64 Ubuntu 24.04.5 LTS, Linux 6.8.0-155-generic, capabilities [container:linux/amd64;isolation=chroot wasm exec]
2026/12/30 08:19:51 tunnel: 404 Not Found: 404 page not found
```

Последняя строка — не ошибка: через этот туннель работает `kubectl exec` для подов, а он
есть только в control plane с [модулем контейнеров](docs/resource-delegation.ru.md).

Агент открывает только исходящие соединения HTTPS, поэтому машина может стоять за
роутером. Программы он запускает от имени того пользователя, который запустил его самого.
Вот файлы релиза и системы, на которых записана их работа:

| Система | Файл | Где записано |
|---|---|---|
| Linux | `uncontained-agent-linux-amd64`, `-arm64`, `-riscv64` | Ubuntu 24.04, Alpine 3.23, [Debian 13](docs/casts/r3-01-machines.txt) |
| macOS | `uncontained-agent-darwin-arm64`, `-amd64` | [macOS 26](docs/casts/r3-01-machines.txt) |
| Windows | `uncontained-agent-windows-amd64.exe`, `-arm64.exe` | [Windows Server 2025](docs/casts/r3-01-machines.txt) |
| FreeBSD | `uncontained-agent-freebsd-amd64` | [FreeBSD 15.0](docs/casts/r3-01-machines.txt) |
| OpenBSD | `uncontained-agent-openbsd-amd64` | [OpenBSD 8.0](docs/casts/r3-01-machines.txt) |
| NetBSD | `uncontained-agent-netbsd-amd64` | [NetBSD 10.1](docs/casts/r3-01-machines.txt) |
| illumos | `uncontained-agent-illumos-amd64` | [OmniOS r151060](docs/casts/r3-01-machines.txt) |
| Plan 9 | `uncontained-agent-plan9-amd64`, `-386` | [9front](docs/casts/r3-01-machines.txt) |
| Android | `uncontained-agent.apk` | [Android 14](docs/android.ru.md) |
| Вкладка браузера | файл не нужен: откройте консоль и нажмите **Make this tab a machine** | Chromium 160 |

В macOS программа, скачанная браузером, попадает в карантин. Скачанная командой `curl`,
она запускается. На Android приложение считывает ссылку как QR-код, который выводит
`join --qr`; все шаги описаны на [странице об Android](docs/android.ru.md). Вкладка на
телефоне или на другом компьютере подключается без токена администратора: создайте в
консоли ссылку для подключения и откройте там адрес, который показан под ней.

Проверьте, что машина работает, и дайте ей задание:

```console
$ kubectl get machines
NAME     OS      ARCH    READY   RTT-MS   AGE
laptop   linux   amd64   True    3        9s
$ kubectl apply -f https://raw.githubusercontent.com/tym83/uncontained/v0.3.0/examples/hello.yaml
program.uncontained.dev/hello created
$ kubectl uncontained output hello-laptop
Linux laptop 6.8.0-155-generic #155-Ubuntu SMP PREEMPT_DYNAMIC Wed Dec  2 12:32:28 UTC 2026 x86_64 x86_64 x86_64 GNU/Linux
hello from Linux
```

Чтобы убрать машину, остановите её агент, а затем удалите объект Machine и учётную
запись, к которой относится её ссылка:

```sh
kubectl delete machine laptop
kubectl -n uncontained-system delete serviceaccount machine-laptop
```

## Если что-то не работает

**`kubectl uncontained join` выводит `namespaces "uncontained-system" not found`, или
появляется сообщение `the server doesn't have a resource type "machines"`.** Control plane
запустился, но ещё не создал свои виды ресурсов. На вашем компьютере это занимает около 15
секунд. Дождитесь их командой
`kubectl wait --for=create namespace/uncontained-system --timeout=60s`. В кластере под не
считается готовым, пока это не сделано.

**У подключённой машины в столбце READY стоит `False`, а её агент выводит
`401 Unauthorized`.** Control plane потерял данные: его под заменили, а тома у него нет.
`kubectl get machines` показывает только машины `linux-…`. Создайте новую ссылку и
прочитайте раздел [«Как сохранить данные»](#как-сохранить-данные).

**Агент выводит `x509: certificate is valid for …, not …`.** Машина обращается по адресу,
которого нет в сертификате. В кластере укажите `host` или `address`, а на своём
компьютере — `--tls-san`. Там сертификат создаётся один раз: остановите control plane,
удалите `data/serving.crt` и `data/serving.key` и запустите его с новыми именами.

**Агент выводит `x509: certificate signed by unknown authority`.** Ссылку создали с
параметром `--no-ca`, но машина видит сертификат самого control plane. Создайте ссылку без
этого параметра.

**Под не создаётся.** Причину показывает команда
`kubectl -n tenant-example get events --field-selector type=Warning`. Сообщение
`exceeded quota` означает, что лимиты не помещаются в квоту тенанта. Control plane просит
лимит в 1 CPU, но его можно уменьшить параметром `resources`: с лимитом 400m он тоже
работает, только запускается около 40 секунд вместо 10.

**`tap` завершается с сообщением `executable file not found in $PATH`.** `cozypkg`
вызывает программы `flux`, `helm` и `cosign`. Установите ту, которую он назвал.
