# Быстрый старт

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

