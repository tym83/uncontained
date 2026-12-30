{{- /*
Static files behind nginx, for the handbook and the lab.

  static-site.config      the ConfigMap with nginx.conf: root, home (where / leads), extra (locations)
  static-site.deployment  root, ready (a page that has to be there), checksum, mounts, volumes
  static-site.service     the Service, and the Ingress when a host is set; takes the root context
*/ -}}

{{- define "static-site.selector" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "static-site.labels" -}}
{{ include "static-site.selector" . }}
app.kubernetes.io/version: {{ .Chart.Version | replace "+" "_" | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "static-site.config" -}}
apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .root.Release.Name }}-nginx
  labels:
    {{- include "static-site.labels" .root | nindent 4 }}
data:
  nginx.conf: |
    # One worker: "auto" starts one for each CPU of the node, and the memory
    # limit is for one.
    worker_processes 1;
    pid /tmp/nginx.pid;
    events { worker_connections 256; }
    http {
      include /etc/nginx/mime.types;
      default_type application/octet-stream;
      client_body_temp_path /tmp/client;
      proxy_temp_path /tmp/proxy;
      fastcgi_temp_path /tmp/fastcgi;
      uwsgi_temp_path /tmp/uwsgi;
      scgi_temp_path /tmp/scgi;
      sendfile on;
      server_tokens off;
      gzip on;
      gzip_static on;
      gzip_types text/css text/javascript application/javascript image/svg+xml;
      server {
        listen 8080;
        root /site;
        absolute_redirect off;
        add_header X-Content-Type-Options nosniff always;
        location = / { return 302 {{ .home }}; }
        location = /healthz { access_log off; return 200; }
        {{- with .extra }}
        {{- . | nindent 8 }}
        {{- end }}
      }
    }
{{- end }}

{{- define "static-site.deployment" -}}
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ .root.Release.Name }}
  labels:
    {{- include "static-site.labels" .root | nindent 4 }}
spec:
  replicas: {{ .root.Values.replicas }}
  selector:
    matchLabels:
      {{- include "static-site.selector" .root | nindent 6 }}
  template:
    metadata:
      labels:
        {{- include "static-site.selector" .root | nindent 8 }}
      annotations:
        checksum/config: {{ .checksum }}
    spec:
      automountServiceAccountToken: false
      securityContext:
        runAsNonRoot: true
        runAsUser: 101
        runAsGroup: 101
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: web
          image: {{ .root.Values.image | quote }}
          command: ["nginx", "-g", "daemon off;"]
          ports:
            - name: http
              containerPort: 8080
          readinessProbe:
            httpGet: {path: {{ .ready }}, port: http}
          livenessProbe:
            httpGet: {path: /healthz, port: http}
          resources:
            {{- toYaml .root.Values.resources | nindent 12 }}
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities:
              drop: ["ALL"]
          volumeMounts:
            - {name: nginx, mountPath: /etc/nginx/nginx.conf, subPath: nginx.conf, readOnly: true}
            - {name: tmp, mountPath: /tmp}
            {{- with .mounts }}
            {{- toYaml . | nindent 12 }}
            {{- end }}
      volumes:
        - name: nginx
          configMap:
            name: {{ .root.Release.Name }}-nginx
        - name: tmp
          emptyDir: {}
        {{- with .volumes }}
        {{- toYaml . | nindent 8 }}
        {{- end }}
{{- end }}

{{- define "static-site.service" -}}
apiVersion: v1
kind: Service
metadata:
  name: {{ .Release.Name }}
  labels:
    {{- include "static-site.labels" . | nindent 4 }}
spec:
  selector:
    {{- include "static-site.selector" . | nindent 4 }}
  ports:
    - {name: http, port: 80, targetPort: http}
{{- if .Values.host }}
{{- $namespace := .Values._namespace | default dict }}
{{- $cluster := .Values._cluster | default dict }}
{{- $class := .Values.ingressClassName | default $namespace.ingress }}
{{- $wildcard := index $cluster "wildcard-secret-name" }}
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: {{ .Release.Name }}
  labels:
    {{- include "static-site.labels" . | nindent 4 }}
  {{- if and .Values.tls (not $wildcard) }}
  annotations:
    cert-manager.io/cluster-issuer: {{ index $cluster "issuer-name" | default "letsencrypt-prod" }}
    {{- if and $class (eq (index $cluster "solver" | default "http01") "http01") }}
    acme.cert-manager.io/http01-ingress-ingressclassname: {{ $class }}
    {{- end }}
  {{- end }}
spec:
  {{- with $class }}
  ingressClassName: {{ . | quote }}
  {{- end }}
  {{- if .Values.tls }}
  tls:
    - hosts: [{{ .Values.host | quote }}]
      {{- if not $wildcard }}
      secretName: {{ .Release.Name }}-tls
      {{- end }}
  {{- end }}
  rules:
    - host: {{ .Values.host | quote }}
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: {{ .Release.Name }}
                port: {name: http}
{{- end }}
{{- end }}
