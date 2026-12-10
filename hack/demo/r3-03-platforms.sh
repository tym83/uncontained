# Cast r3-03-platforms: one program with native builds for three systems and a wasm
# build for the rest; each machine gets the best build it can run.
. "$(dirname "$0")/lib.sh"
FILES=${FILES:?URL serving primes-<os>-amd64}
p "grep -A3 -E '^  (platforms|wasm):' examples/platforms.yaml"
p "sed 's|FILES|$FILES|' examples/platforms.yaml | kubectl apply -f -"
PAUSE=0 p "sleep 20; kubectl get runs -l uncontained.dev/program=primes-builds -o custom-columns=RUN:.metadata.name,OS:.spec.os,PLATFORM:.spec.platform,PHASE:.status.phase"
for r in unc-linux unc-9front gh-windows macbook; do
  PAUSE=0.5 p "kubectl uncontained output primes-builds-$r | sed -n '2,3p'"
done
p "kubectl delete program primes-builds"
