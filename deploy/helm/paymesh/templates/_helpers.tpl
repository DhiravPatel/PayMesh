{{/* Chart name. */}}
{{- define "paymesh.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* Fully qualified app name. */}}
{{- define "paymesh.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "paymesh.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* Common labels. */}}
{{- define "paymesh.labels" -}}
helm.sh/chart: {{ include "paymesh.chart" . }}
app.kubernetes.io/name: {{ include "paymesh.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: paymesh
{{- end -}}

{{/* Selector labels; call with (dict "ctx" . "component" "api"). */}}
{{- define "paymesh.selectorLabels" -}}
app.kubernetes.io/name: {{ include "paymesh.name" .ctx }}
app.kubernetes.io/instance: {{ .ctx.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{- define "paymesh.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "paymesh.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{- define "paymesh.image" -}}
{{- if .Values.image.digest -}}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) -}}
{{- end -}}
{{- end -}}

{{/* Name of the Secret holding database-url, master-key and secret-pepper. */}}
{{- define "paymesh.secretName" -}}
{{- if .Values.secrets.existingSecret -}}
{{- .Values.secrets.existingSecret -}}
{{- else -}}
{{- include "paymesh.fullname" . -}}
{{- end -}}
{{- end -}}

{{/* Fail early on missing required values. */}}
{{- define "paymesh.validate" -}}
{{- if not .Values.config.publicBaseUrl -}}
{{- fail "config.publicBaseUrl is required (PAYMESH_PUBLIC_BASE_URL)" -}}
{{- end -}}
{{- if and .Values.ingress.enabled (not .Values.config.trustedProxies) -}}
{{- fail "config.trustedProxies is required with ingress.enabled: set the CIDRs of the ingress controller pods (for example the pod network, 10.0.0.0/8). Without it every request seems to come from the ingress, so the per-address rate limits of the public checkout pages become one bucket that anybody can empty for all customers" -}}
{{- end -}}
{{- if and (has .Values.service.type (list "LoadBalancer" "NodePort")) (not .Values.config.trustedProxies) (ne (toString .Values.service.externalTrafficPolicy) "Local") -}}
{{- fail (printf "service.type %s needs the client address: set config.trustedProxies to the CIDRs of a load balancer that sets X-Forwarded-For, or service.externalTrafficPolicy: Local for one that passes connections through. Otherwise every request seems to come from a node, so the per-address rate limits of the public checkout pages become one bucket that anybody can empty for all customers" .Values.service.type) -}}
{{- end -}}
{{- range $p := splitList "," (toString .Values.config.trustedProxies) -}}
{{- if regexMatch "/0+$" (trim $p) -}}
{{- fail (printf "config.trustedProxies must not contain %s: it trusts X-Forwarded-For from every address, so anybody can pick the client address PayMesh rate-limits and records. List only the CIDRs of your ingress controller or load balancer" (trim $p)) -}}
{{- end -}}
{{- end -}}
{{- if not .Values.secrets.existingSecret -}}
{{- $_ := required "secrets.databaseUrl is required when secrets.existingSecret is empty" .Values.secrets.databaseUrl -}}
{{- $_ := required "secrets.masterKey (base64 of 32 bytes) is required when secrets.existingSecret is empty" .Values.secrets.masterKey -}}
{{- $_ := required "secrets.secretPepper is required when secrets.existingSecret is empty" .Values.secrets.secretPepper -}}
{{- if .Values.metrics.requireToken -}}
{{- $_ := required "secrets.metricsToken is required when metrics.requireToken is true and secrets.existingSecret is empty" .Values.secrets.metricsToken -}}
{{- end -}}
{{- if .Values.heartbeat.enabled -}}
{{- $_ := required "secrets.heartbeatUrl is required when heartbeat.enabled is true and secrets.existingSecret is empty" .Values.secrets.heartbeatUrl -}}
{{- end -}}
{{- if and .Values.heartbeat.enabled .Values.heartbeat.failUrl -}}
{{- $_ := required "secrets.heartbeatFailUrl is required when heartbeat.failUrl is true and secrets.existingSecret is empty" .Values.secrets.heartbeatFailUrl -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/* Endpoint-less Service behind ingress.blockedPaths. */}}
{{- define "paymesh.blockedServiceName" -}}
{{- printf "%s-blocked" (include "paymesh.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* Secret key the migration Job reads PAYMESH_DATABASE_URL from: the schema owner's DSN when one is configured
(docs/operations/database-roles.md), else the same DSN as the pods. */}}
{{- define "paymesh.migrationDatabaseUrlKey" -}}
{{- if .Values.migrations.databaseUrlKey -}}
{{- .Values.migrations.databaseUrlKey -}}
{{- else if and (not .Values.secrets.existingSecret) .Values.secrets.migrationDatabaseUrl -}}
migration-database-url
{{- else -}}
database-url
{{- end -}}
{{- end -}}

{{/* PAYMESH_* environment shared by api, worker and the migration job; call with (dict "ctx" . "mode" "api"),
optionally with "dbKey" (the Secret key of PAYMESH_DATABASE_URL, default database-url). */}}
{{- define "paymesh.env" -}}
{{- $v := .ctx.Values -}}
- name: PAYMESH_MODE
  value: {{ .mode | quote }}
- name: PAYMESH_ENVIRONMENT_MODE
  value: {{ $v.config.environmentMode | quote }}
- name: PAYMESH_HTTP_ADDR
  value: ":8080"
- name: PAYMESH_PUBLIC_BASE_URL
  value: {{ $v.config.publicBaseUrl | quote }}
- name: PAYMESH_DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ include "paymesh.secretName" .ctx }}
      key: {{ .dbKey | default "database-url" }}
- name: PAYMESH_DATABASE_MAX_CONNS
  value: {{ $v.config.databaseMaxConns | quote }}
{{- if not (kindIs "invalid" $v.config.databaseRequireVerifiedTls) }}
- name: PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS
  value: {{ $v.config.databaseRequireVerifiedTls | quote }}
{{- end }}
{{- if not (kindIs "invalid" $v.config.databaseRequireRestrictedRole) }}
- name: PAYMESH_DATABASE_REQUIRE_RESTRICTED_ROLE
  value: {{ $v.config.databaseRequireRestrictedRole | quote }}
{{- end }}
{{- with $v.config.clamavAddr }}
- name: PAYMESH_CLAMAV_ADDR
  value: {{ . | quote }}
{{- end }}
- name: PAYMESH_KEK_PROVIDER
  value: {{ $v.config.kekProvider | quote }}
{{- if eq $v.config.kekProvider "file" }}
- name: PAYMESH_MASTER_KEY_FILE
  value: /etc/paymesh/keys/master.key
{{- end }}
{{- if $v.config.vault.addr }}
- name: PAYMESH_VAULT_ADDR
  value: {{ $v.config.vault.addr | quote }}
- name: PAYMESH_VAULT_TRANSIT_KEY
  value: {{ $v.config.vault.transitKey | quote }}
{{- end }}
- name: PAYMESH_SECRET_PEPPER
  valueFrom:
    secretKeyRef:
      name: {{ include "paymesh.secretName" .ctx }}
      key: secret-pepper
{{- /* Present only during a pepper rotation (docs/operations/pepper-rotation.md). */}}
- name: PAYMESH_SECRET_PEPPER_PREVIOUS
  valueFrom:
    secretKeyRef:
      name: {{ include "paymesh.secretName" .ctx }}
      key: secret-pepper-previous
      optional: true
{{- if eq $v.config.email.transport "smtp" }}
- name: PAYMESH_EMAIL_TRANSPORT
  value: smtp
- name: PAYMESH_EMAIL_FROM
  value: {{ $v.config.email.from | quote }}
- name: PAYMESH_SMTP_ADDR
  value: {{ $v.config.email.smtpAddr | quote }}
- name: PAYMESH_SMTP_TLS
  value: {{ $v.config.email.smtpTls | quote }}
{{- if $v.config.email.smtpUsername }}
- name: PAYMESH_SMTP_USERNAME
  value: {{ $v.config.email.smtpUsername | quote }}
- name: PAYMESH_SMTP_PASSWORD
  valueFrom:
    secretKeyRef:
      name: {{ include "paymesh.secretName" .ctx }}
      key: smtp-password
{{- end }}
{{- end }}
- name: PAYMESH_DATA_DIR
  value: /var/lib/paymesh
- name: PAYMESH_LOG_LEVEL
  value: {{ $v.config.logLevel | quote }}
- name: PAYMESH_SANDBOX_ENABLED
  value: {{ $v.config.sandboxEnabled | quote }}
- name: PAYMESH_WORKER_CONCURRENCY
  value: {{ $v.config.workerConcurrency | quote }}
- name: PAYMESH_WEBHOOK_MAX_ATTEMPTS
  value: {{ $v.config.webhookMaxAttempts | quote }}
- name: PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS
  value: {{ $v.config.webhookAllowPrivateNetworks | quote }}
- name: PAYMESH_IDEMPOTENCY_RETENTION
  value: {{ $v.config.idempotencyRetention | quote }}
- name: PAYMESH_INBOUND_PAYLOAD_RETENTION
  value: {{ $v.config.inboundPayloadRetention | quote }}
- name: PAYMESH_TRUSTED_PROXIES
  value: {{ $v.config.trustedProxies | quote }}
- name: PAYMESH_RATE_LIMIT_STORE
  value: {{ $v.config.rateLimitStore | quote }}
- name: PAYMESH_SESSION_SECURE_COOKIE
  value: {{ $v.config.sessionSecureCookie | quote }}
- name: PAYMESH_REDIS_URL
  value: {{ $v.config.redisUrl | quote }}
- name: PAYMESH_RABBITMQ_URL
  value: {{ $v.config.rabbitmqUrl | quote }}
- name: PAYMESH_OTEL_EXPORTER_OTLP_ENDPOINT
  value: {{ $v.config.otlpEndpoint | quote }}
- name: PAYMESH_TELEMETRY
  value: {{ $v.config.telemetry | quote }}
{{- if $v.metrics.requireToken }}
- name: PAYMESH_METRICS_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ include "paymesh.secretName" .ctx }}
      key: metrics-token
{{- end }}
{{- if $v.heartbeat.enabled }}
- name: PAYMESH_HEARTBEAT_URL
  valueFrom:
    secretKeyRef:
      name: {{ include "paymesh.secretName" .ctx }}
      key: heartbeat-url
{{- if $v.heartbeat.failUrl }}
- name: PAYMESH_HEARTBEAT_FAIL_URL
  valueFrom:
    secretKeyRef:
      name: {{ include "paymesh.secretName" .ctx }}
      key: heartbeat-fail-url
{{- end }}
- name: PAYMESH_HEARTBEAT_INTERVAL
  value: {{ $v.heartbeat.interval | quote }}
- name: PAYMESH_HEARTBEAT_MAX_LAG
  value: {{ $v.heartbeat.maxLag | quote }}
{{- end }}
{{- if $v.secrets.licenseSecret }}
- name: PAYMESH_LICENSE_FILE
  value: /etc/paymesh/license/license
{{- end }}
{{- with $v.extraEnv }}
{{ toYaml . }}
{{- end }}
{{- end -}}

{{/* Volume mounts shared by all PayMesh containers. */}}
{{- define "paymesh.volumeMounts" -}}
- name: tmp
  mountPath: /tmp
- name: data
  mountPath: /var/lib/paymesh
{{- if eq .Values.config.kekProvider "file" }}
- name: master-key
  mountPath: /etc/paymesh/keys
  readOnly: true
{{- end }}
{{- if .Values.secrets.licenseSecret }}
- name: license
  mountPath: /etc/paymesh/license
  readOnly: true
{{- end }}
{{- with .Values.extraVolumeMounts }}
{{ toYaml . }}
{{- end }}
{{- end -}}

{{/* Volumes shared by all PayMesh pods; call with (dict "ctx" . "persistent" true). */}}
{{- define "paymesh.volumes" -}}
{{- $v := .ctx.Values -}}
- name: tmp
  emptyDir:
    sizeLimit: 256Mi
- name: data
{{- if and .persistent $v.persistence.enabled }}
  persistentVolumeClaim:
    claimName: {{ default (printf "%s-data" (include "paymesh.fullname" .ctx)) $v.persistence.existingClaim }}
{{- else }}
  emptyDir:
    sizeLimit: 1Gi
{{- end }}
{{- if eq $v.config.kekProvider "file" }}
# The Secret volume is root:65532 0440 (fsGroup); PayMesh rejects group-readable key files
# (internal/vault LoadKeyFile, TST-SEC-005), so the key-init container copies it into a memory-backed
# emptyDir as 65532:65532 0400.
- name: master-key-src
  secret:
    secretName: {{ include "paymesh.secretName" .ctx }}
    defaultMode: 0440
    items:
      - key: master-key
        path: master.key
- name: master-key
  emptyDir:
    medium: Memory
    sizeLimit: 1Mi
{{- end }}
{{- if $v.secrets.licenseSecret }}
- name: license
  secret:
    secretName: {{ $v.secrets.licenseSecret }}
    defaultMode: 0440
{{- end }}
{{- with $v.extraVolumes }}
{{ toYaml . }}
{{- end }}
{{- end -}}

{{/* Init container that installs the master key with mode 0400 (kekProvider=file). */}}
{{- define "paymesh.initContainers" -}}
{{- if eq .Values.config.kekProvider "file" }}
initContainers:
  - name: key-init
    image: {{ .Values.keyInit.image | quote }}
    imagePullPolicy: {{ .Values.keyInit.pullPolicy }}
    command:
      - sh
      - -c
      - umask 077 && cp /secret/master.key /etc/paymesh/keys/master.key && chmod 0400 /etc/paymesh/keys/master.key
    securityContext:
      {{- toYaml .Values.securityContext | nindent 6 }}
    resources:
      requests: {cpu: 10m, memory: 16Mi}
      limits: {memory: 32Mi}
    volumeMounts:
      - name: master-key-src
        mountPath: /secret
        readOnly: true
      - name: master-key
        mountPath: /etc/paymesh/keys
{{- end }}
{{- end -}}

{{/* Container lifecycle (optional pre-stop sleep). */}}
{{- define "paymesh.lifecycle" -}}
{{- if gt (int .Values.preStopSleepSeconds) 0 }}
lifecycle:
  preStop:
    sleep:
      seconds: {{ int .Values.preStopSleepSeconds }}
{{- end }}
{{- end -}}

{{/* Pod annotations that roll pods when chart-managed secrets change. */}}
{{- define "paymesh.checksums" -}}
{{- if not .Values.secrets.existingSecret }}
{{- $sum := printf "%s|%s|%s" .Values.secrets.databaseUrl .Values.secrets.masterKey .Values.secrets.secretPepper }}
{{- if or .Values.secrets.migrationDatabaseUrl .Values.secrets.metricsToken }}
{{- $sum = printf "%s|%s|%s" $sum .Values.secrets.migrationDatabaseUrl .Values.secrets.metricsToken }}
{{- end }}
{{- with .Values.secrets.secretPepperPrevious }}
{{- $sum = printf "%s|previous-pepper|%s" $sum . }}
{{- end }}
checksum/secret: {{ $sum | sha256sum }}
{{- end }}
{{- end -}}
