# Helpers for recorded demos: show a prompt and the command as typed, then
# run it. Source this file; set KUBECONFIG first.
p() {
  printf '\033[1;32m$\033[0m '
  local s="$*" i
  for ((i = 0; i < ${#s}; i++)); do printf '%s' "${s:i:1}"; sleep 0.02; done
  echo
  eval "$*"
  sleep "${PAUSE:-1.5}"
}
say() { printf '\033[1;34m# %s\033[0m\n' "$*"; sleep 1; }
