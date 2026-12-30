{{- define "uncontained.selector" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "uncontained.labels" -}}
{{ include "uncontained.selector" . }}
app.kubernetes.io/version: {{ .Chart.Version | replace "+" "_" | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- /* The URL inside the cluster, with the certificate of the CA in the keys. */ -}}
{{- define "uncontained.internalURL" -}}
https://{{ .Release.Name }}.{{ .Release.Namespace }}.svc
{{- end }}

{{- /* The URL that machines outside the cluster use. */ -}}
{{- define "uncontained.url" -}}
{{- if or .Values.host .Values.address -}}
https://{{ .Values.host | default .Values.address }}
{{- else -}}
{{ include "uncontained.internalURL" . }}
{{- end -}}
{{- end }}

{{- define "uncontained.podSecurity" -}}
runAsNonRoot: true
runAsUser: 65532
runAsGroup: 65532
fsGroup: 65532
seccompProfile:
  type: RuntimeDefault
{{- end }}

{{- define "uncontained.containerSecurity" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop: ["ALL"]
{{- end }}
