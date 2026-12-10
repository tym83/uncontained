# Cast r4-02-reschedule: the laptop goes away; the controller moves its Run to another
# machine, which resumes from the last checkpoint.
. "$(dirname "$0")/lib.sh"
S=${MAC_AGENT_DIR:?}
p "kubectl patch program primes --type merge -p '{\"spec\":{\"preferred\":[{\"weight\":10,\"selector\":{\"matchLabels\":{\"uncontained.dev/os\":\"freebsd\"}}}]}}'"
p "kubectl uncontained move primes-0 --to macbook"
PAUSE=0 p "until kubectl get run primes-0 -o jsonpath={.status.machine} | grep -q macbook; do sleep 3; done; sleep 8; kubectl get run primes-0 -o wide"
p "kubectl uncontained output primes-0 | grep step | tail -2"
say "the lid closes: the agent on the MacBook stops"
kill "$(cat $S/mac-agent.pid)"; sleep 1
p "kubectl get machines macbook"
PAUSE=0 p "until kubectl get machine macbook -o jsonpath='{.status.conditions[0].status}' | grep -q False; do sleep 5; done; kubectl get machines macbook; kubectl get machine macbook -o jsonpath='{.status.conditions[0].message}{\"\\n\"}'"
PAUSE=0 p "sleep 10; kubectl get run primes-0 -o wide"
p "kubectl uncontained output primes-0 | grep -E 'resumed|step' | tail -3"
p "kubectl get run primes-0 -o jsonpath='{range .status.history[-3:]}{.since}  {.os}/{.machine}  ({.reason}){\"\\n\"}{end}'"
