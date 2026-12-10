# Cast r6-01-image: one OCI image index with native builds for five systems; every
# machine pulls the variant for its own OS and runs it as a process.
. "$(dirname "$0")/lib.sh"
REGISTRY=${REGISTRY:?registry the machines reach}
CRANE=${CRANE:-"kubectl --context admin@workshop -n tenant-physis exec unc-build -- /data/bin/crane"}
p "$CRANE manifest --insecure 127.0.0.1:5000/primes:v1 | python3 -c 'import json,sys; [print(m[\"platform\"][\"os\"]+\"/\"+m[\"platform\"][\"architecture\"], m[\"digest\"][:19]) for m in json.load(sys.stdin)[\"manifests\"]]'"
p "kubectl get machines -o custom-columns=NAME:.metadata.name,CAPABILITIES:.status.capabilities"
p "sed 's|REGISTRY|$REGISTRY|' examples/image.yaml | kubectl apply -f -"
PAUSE=0 p "sleep 20; kubectl get runs -l uncontained.dev/program=primes-image -o custom-columns=RUN:.metadata.name,PLATFORM:.spec.platform,PHASE:.status.phase"
for m in unc-linux unc-omnios unc-netbsd; do
  PAUSE=0.5 p "kubectl uncontained output primes-image-$m | head -4"
done
p "kubectl delete program primes-image"
