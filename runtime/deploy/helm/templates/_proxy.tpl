{{- define "lyon.proxyEnv" -}}
{{- with .Values.controlPlane.proxySecretName }}
{{- range $key := list "HTTP_PROXY" "HTTPS_PROXY" }}
- name: {{ $key }}
  valueFrom:
    secretKeyRef:
      name: {{ $.Values.controlPlane.proxySecretName | quote }}
      key: {{ $key }}
      optional: true
{{- end }}
- name: NO_PROXY
  value: {{ $.Values.controlPlane.noProxy | default "127.0.0.1,localhost,10.42.0.0/16,10.43.0.0/16,172.18.0.0/16,.svc,.cluster.local,lyon-postgres,lyon-redis,lyon-minio,lyon-searxng,lyon-control-http,lyon-control-internal,lyon-control-relay,lyon-control-tunnel,lyon-control-egress" | quote }}
{{- end }}
{{- end }}
