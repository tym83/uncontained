# Cast r6-02-portability-matrix: one image on every operating system of the stand. unc-hello is
# an OCI index with a native variant per system and a wasip1 variant; each
# agent pulls the variant for its own OS (or the wasm one) and runs it.
. "$(dirname "$0")/lib.sh"
TAG=${TAG:?image tag}
cat > /tmp/hello-everywhere.yaml <<YAML
apiVersion: uncontained.dev/v1alpha1
kind: Program
metadata: {name: hello}
spec:
  image: ghcr.io/tym83/unc-hello:$TAG
  platforms: [linux/amd64, darwin/arm64, windows/amd64, freebsd/amd64, openbsd/amd64, netbsd/amd64, illumos/amd64, plan9/amd64, wasip1/wasm]
  variants: [{args: [-once]}]
  restartPolicy: Never
YAML
p "kubectl get machines -o custom-columns=NAME:.metadata.name,OS:.status.osVersion,CAPABILITIES:.status.capabilities | cut -c1-138"
p "cat /tmp/hello-everywhere.yaml"
p "kubectl apply -f /tmp/hello-everywhere.yaml"
PAUSE=0 p "sleep 40; kubectl get runs -l uncontained.dev/program=hello -o custom-columns=RUN:.metadata.name,PLATFORM:.spec.platform,PHASE:.status.phase"
for r in $(kubectl get runs -l uncontained.dev/program=hello -o jsonpath='{.items[*].metadata.name}'); do
  PAUSE=0.3 p "kubectl uncontained output $r | tail -1"
done
p "kubectl delete program hello"
