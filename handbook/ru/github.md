# Раннеры GitHub Actions без хранимого секрета

Раннер процесса `stand-agent` запрашивает у GitHub токен OIDC (audience `uncontained`) и
передаёт его агенту как bearer-токен. Каждые четыре минуты он записывает в файл новый токен,
а агент перечитывает этот файл каждые 30 секунд.

Control plane принимает такие токены благодаря `AuthenticationConfiguration` (параметр
`--authentication-config`):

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

Машины подключаются от имени этого пользователя:

```sh
kubectl uncontained join gh-windows --bind-user github:tym83/uncontained:stand-agent --token-only >/dev/null
kubectl uncontained join gh-macos   --bind-user github:tym83/uncontained:stand-agent --token-only >/dev/null
gh workflow run stand-agent -R tym83/uncontained -f server=https://<control plane>
```
