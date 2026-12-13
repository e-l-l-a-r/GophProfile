{{/*
Expand the name of the chart.
*/}}
{{- define "gophprofile.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "gophprofile.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "gophprofile.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "gophprofile.labels" -}}
helm.sh/chart: {{ include "gophprofile.chart" . }}
{{ include "gophprofile.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "gophprofile.selectorLabels" -}}
app.kubernetes.io/name: {{ include "gophprofile.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "gophprofile.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "gophprofile.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Имя Secret с секретами приложения. Если задан existingSecret (заранее созданный
в кластере — external-secrets, SOPS, kubectl), чарт свой Secret не создаёт:
секреты не попадают в values релиза и историю команд.
*/}}
{{- define "gophprofile.secretName" -}}
{{- default (printf "%s-secrets" (include "gophprofile.fullname" .)) .Values.existingSecret }}
{{- end }}

{{/*
Вызов: include "gophprofile.componentLabels" (dict "root" $ "component" "server").
root — корневой контекст: внутри хелпера точка — словарь, а вложенным
labels нужны .Chart/.Release/.Values.
*/}}

{{- define "gophprofile.componentSelectorLabels" -}}
{{ include "gophprofile.selectorLabels" .root }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{- define "gophprofile.componentLabels" -}}
{{ include "gophprofile.labels" .root }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{/*
Hashes
*/}}

{{- define "config.checksum" -}}
{{- include (print $.Template.BasePath "/configmap.yaml") . | sha256sum -}}
{{- end }}

{{- define "secrets.checksum" -}}
{{- include (print $.Template.BasePath "/secret.yaml") . | sha256sum -}}
{{- end }}
