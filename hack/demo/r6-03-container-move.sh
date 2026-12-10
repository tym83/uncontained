# Cast r6-03-container-move: a container with state moves between operating systems. The
# image is unc-hello (native variants for every system); its counter lives
# in the volume $UNC_STATE, which the agent packs into the Run's checkpoint
# and unpacks on the next machine. TAG: the image tag; HOPS: machines.
. "$(dirname "$0")/lib.sh"
TAG=${TAG:?image tag}
HOPS=${HOPS:-"unc-img-freebsd gh-windows unc-img-omnios"}
count() { kubectl get run counter-0 -o jsonpath='{.status.checkpoint.data}' | base64 -d | tar -xzOf - count; }
cat > /tmp/counter.yaml <<YAML
apiVersion: uncontained.dev/v1alpha1
kind: Program
metadata: {name: counter}
spec:
  replicas: 1
  preferred: [{weight: 100, selector: {matchLabels: {uncontained.dev/os: linux}}}]
  image: ghcr.io/tym83/unc-hello:$TAG
  platforms: [linux/amd64, darwin/arm64, windows/amd64, freebsd/amd64, openbsd/amd64, netbsd/amd64, illumos/amd64]
  state: {adapter: volume, intervalSeconds: 5}
  variants: [{args: [-tick, 2s], env: [{name: PORT, value: "18090"}]}]
  restartPolicy: Always
YAML
p "cat /tmp/counter.yaml"
p "kubectl apply -f /tmp/counter.yaml"
PAUSE=0 p "sleep 25; kubectl get run counter-0 -o wide"
p "kubectl uncontained output counter-0 | tail -3"
for m in $HOPS; do
  say "before the move: the checkpoint holds count=$(count) from $(kubectl get run counter-0 -o jsonpath='{.status.checkpoint.machine}')"
  p "kubectl uncontained move counter-0 --to $m"
  PAUSE=0 p "sleep 40; kubectl get run counter-0 -o wide"
  p "kubectl uncontained output counter-0 | grep -E 'state|count=' | head -2; kubectl uncontained output counter-0 | tail -2"
done
p "kubectl get run counter-0 -o jsonpath='{range .status.history[*]}{.since}  {.os}/{.machine}  ({.reason}){\"\\n\"}{end}'"
p "kubectl get run counter-0 -o jsonpath='{.status.checkpoint.adapter} #{.status.checkpoint.sequence} from {.status.checkpoint.machine}: ' && kubectl get run counter-0 -o jsonpath='{.status.checkpoint.data}' | base64 -d | tar -tvzf -"
p "kubectl delete program counter"
