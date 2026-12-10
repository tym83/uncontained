# Cast r3-02-hello: one kubectl apply, the same job on every operating system.
. "$(dirname "$0")/lib.sh"
p "cat examples/hello.yaml"
p "kubectl apply -f examples/hello.yaml"
PAUSE=12 p "kubectl get runs -l uncontained.dev/program=hello -o wide"
p "kubectl get runs -l uncontained.dev/program=hello -o wide"
for r in $(kubectl get runs -l uncontained.dev/program=hello -o jsonpath='{.items[*].metadata.name}'); do
  PAUSE=0.5 p "kubectl uncontained output $r"
done
p "kubectl delete program hello"
