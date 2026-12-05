# Cast r4-01-wasm-move: one wasm job hops between operating systems and keeps counting
# from its last checkpoint (application-level state, not process migration).
. "$(dirname "$0")/lib.sh"
out() { kubectl uncontained output primes-0 | tail -${1:-3}; }
p "kubectl get program primes -o jsonpath='{.spec}' | python3 -m json.tool"
p "kubectl get runs -o wide"
p "kubectl uncontained output primes-0 | tail -3"
for m in unc-9front gh-windows macbook unc-omnios; do
  p "kubectl uncontained move primes-0 --to $m"
  PAUSE=0 p "sleep 28; kubectl get run primes-0 -o wide"
  PAUSE=1 p "kubectl uncontained output primes-0 | grep -E 'resumed|step' | tail -3"
done
p "kubectl get run primes-0 -o jsonpath='{range .status.history[*]}{.since}  {.os}/{.machine}  ({.reason}){\"\\n\"}{end}'"
p "kubectl get run primes-0 -o jsonpath='{.status.checkpoint.sequence} {.status.checkpoint.os} {.status.checkpoint.data}' | cut -c1-120"
