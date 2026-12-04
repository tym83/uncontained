# Cast r6-05-illumos-zones: Pods on illumos in non-global zones. Each Pod gets a zone
# cloned from a template, its own address from the machine's pod CIDR
# (exclusive IP on an etherstub) and its limits as capped-cpu and
# capped-memory; a Service spans a Linux Pod and two zones.
# ZHOST: ssh target of the illumos machine (for zoneadm and zonecfg).
. "$(dirname "$0")/lib.sh"
HELLO=${HELLO:-ghcr.io/tym83/unc-hello:sha-e8ca2b5}
omnios() { ssh -n -i ~/.ssh/id_unc_mod -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR "$ZHOST" "$@"; }
say "The illumos node runs Pods in zones and hands out addresses from its pod CIDR"
p "kubectl get nodes -L kubernetes.io/os,uncontained.dev/isolation"
p "kubectl get machine z-omnios -o jsonpath='{.status.capabilities} {.status.podCIDR}{\"\\n\"}'"
say "Two replicas on illumos with limits, one Pod on Linux"
cat > /tmp/16b.yaml <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: hello-illumos}
spec:
  replicas: 2
  selector: {matchLabels: {app: hello}}
  template:
    metadata: {labels: {app: hello}}
    spec:
      nodeSelector: {kubernetes.io/os: illumos}
      containers:
      - name: hello
        image: $HELLO
        resources: {limits: {cpu: 500m, memory: 256Mi}}
YAML
PAUSE=0.5 p "grep -A3 'containers:' /tmp/16b.yaml; kubectl apply -f /tmp/16b.yaml"
PAUSE=0.5 p "kubectl run hello-linux -l app=hello --image=$HELLO --overrides='{\"spec\":{\"nodeSelector\":{\"kubernetes.io/os\":\"linux\"}}}'"
PAUSE=0 p "time kubectl wait pod -l app=hello --for=condition=Ready --timeout=300s >/dev/null; kubectl get pods -o wide | cut -c1-110"
say "On the machine: one zone per Pod, cloned from the template, with the Pod's caps"
p "omnios zoneadm list -cv"
z=$(omnios zoneadm list | grep '^unc-' | head -1)
p "omnios sudo zonecfg -z $z info net; omnios sudo zonecfg -z $z info capped-cpu; omnios sudo zonecfg -z $z info capped-memory"
p "omnios sudo prctl -n zone.cpu-cap -i zone $z | tail -2"
say "Both replicas listen on :8080 on one machine: each zone has its own network stack"
p "omnios sudo zlogin $z ps -eo pid,args | grep -E 'PID|hello'; omnios sudo zlogin $z netstat -an -f inet | grep 8080"
say "A Service over the Linux Pod and the two zones"
p "kubectl expose pod hello-linux --name hello --selector app=hello --port 80 --target-port 8080"
PAUSE=0 p "sleep 4; kubectl get endpointslices -l kubernetes.io/service-name=hello -o jsonpath='{range .items[*].endpoints[*]}{.addresses[0]} {.nodeName}{\"\\n\"}{end}'"
p "for i in \$(seq 1 30); do curl -s -m 3 \$(kubectl get svc hello -o jsonpath={.spec.clusterIP}); done | sort | uniq -c"
say "Deleting the Pods removes their zones"
PAUSE=0 p "kubectl delete svc hello; kubectl delete deploy hello-illumos; kubectl delete pod hello-linux; sleep 12"
p "omnios zoneadm list -cv"
