# Cast r3-01-machines: every operating system in one table.
. "$(dirname "$0")/lib.sh"
say "Machines: VMs in the workshop cluster, a MacBook behind NAT, CI runners"
p "kubectl get machines -o wide"
p "kubectl get machines -o custom-columns=NAME:.metadata.name,OS:.status.os,VERSION:.status.osVersion,AGENT:.status.agentVersion,RTT-MS:.status.rttMilliseconds"
