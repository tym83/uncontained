# Joining GitHub Actions runners without a stored secret

A runner of the `stand-agent` workflow requests an OIDC token from GitHub
(audience `uncontained`) and gives it to the agent as its bearer token,
writing a fresh one to the token file every four minutes; the agent reads
the file again every 30 seconds.

The control plane accepts these tokens with an
`AuthenticationConfiguration` (`--authentication-config`):

```yaml
apiVersion: apiserver.config.k8s.io/v1
kind: AuthenticationConfiguration
jwt:
- issuer:
    url: https://token.actions.githubusercontent.com
    audiences: [uncontained]
  claimValidationRules:
  - expression: "claims.repository == 'tym83/uncontained'"
    message: only jobs of tym83/uncontained
  - expression: "claims.job_workflow_ref.startsWith('tym83/uncontained/.github/workflows/stand-agent.yaml@')"
    message: only the stand-agent workflow
  claimMappings:
    username:
      expression: "'github:' + claims.repository + ':stand-agent'"
```

and the machines are joined for that user:

```sh
kubectl uncontained join gh-windows --bind-user github:tym83/uncontained:stand-agent --token-only >/dev/null
kubectl uncontained join gh-macos   --bind-user github:tym83/uncontained:stand-agent --token-only >/dev/null
gh workflow run stand-agent -R tym83/uncontained -f server=https://<control plane>
```
