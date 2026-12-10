# Cast r1-02-gc: deleting a Program lets the garbage collector delete its Runs,
# and the agents stop the processes.
. "$(dirname "$0")/lib.sh"
p "kubectl apply -f examples/sleeper.yaml"
PAUSE=25 p "kubectl get runs -l uncontained.dev/program=sleeper -o wide"
p "kubectl get runs -l uncontained.dev/program=sleeper -o wide"
p "kubectl get run -l uncontained.dev/program=sleeper -o jsonpath='{.items[0].metadata.ownerReferences}' | python3 -m json.tool"
p "kubectl delete program sleeper"
PAUSE=6 p "kubectl get runs -l uncontained.dev/program=sleeper"
say "are the processes gone? ask every machine"
p "kubectl apply -f examples/find-sleeper.yaml"
PAUSE=1 p "sleep 30; kubectl get runs -l uncontained.dev/program=find-sleeper"
PAUSE=3 p "for r in \$(kubectl get runs -l uncontained.dev/program=find-sleeper -o name); do printf '%-26s ' \${r#run.uncontained.dev/}; kubectl uncontained output \${r#run.uncontained.dev/}; done"
p "kubectl delete program find-sleeper"
