{{/*
Expand the name of the chart.
*/}}
{{- define "provider-percona-xtradb-cluster.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "provider-percona-xtradb-cluster.fullname" -}}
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
{{- define "provider-percona-xtradb-cluster.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "provider-percona-xtradb-cluster.labels" -}}
helm.sh/chart: {{ include "provider-percona-xtradb-cluster.chart" . }}
{{ include "provider-percona-xtradb-cluster.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "provider-percona-xtradb-cluster.selectorLabels" -}}
app.kubernetes.io/name: {{ include "provider-percona-xtradb-cluster.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "provider-percona-xtradb-cluster.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "provider-percona-xtradb-cluster.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Container image
*/}}
{{- define "provider-percona-xtradb-cluster.image" -}}
{{- $tag := default .Chart.AppVersion .Values.image.tag -}}
{{- printf "%s:%s" .Values.image.repository $tag -}}
{{- end }}

{{/*
Name of the Secret holding the admission webhook's serving certificate
*/}}
{{- define "provider-percona-xtradb-cluster.admissionSecretName" -}}
{{- printf "%s-admission-cert" (include "provider-percona-xtradb-cluster.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
The admission webhook's serving certificate: from values, else the Secret the
previous release created, else a new CA and certificate.
*/}}
{{- define "provider-percona-xtradb-cluster.admissionCerts" -}}
{{- $certs := .Values.admission.certs }}
{{- $current := lookup "v1" "Secret" .Release.Namespace (include "provider-percona-xtradb-cluster.admissionSecretName" .) }}
{{- if and (index $certs "tls.crt") (index $certs "tls.key") (index $certs "ca.crt") }}
tls.crt: {{ index $certs "tls.crt" | b64enc }}
tls.key: {{ index $certs "tls.key" | b64enc }}
ca.crt: {{ index $certs "ca.crt" | b64enc }}
{{- else if and $current (index $current.data "ca.crt") }}
tls.crt: {{ index $current.data "tls.crt" }}
tls.key: {{ index $current.data "tls.key" }}
ca.crt: {{ index $current.data "ca.crt" }}
{{- else }}
{{- $service := include "provider-percona-xtradb-cluster.fullname" . }}
{{- $dnsName := printf "%s.%s.svc" $service .Release.Namespace }}
{{- $altNames := list $service (printf "%s.%s" $service .Release.Namespace) $dnsName (printf "%s.cluster.local" $dnsName) }}
{{- $ca := genCA (printf "%s-admission-ca" $service) 3650 }}
{{- $cert := genSignedCert $dnsName nil $altNames 3650 $ca }}
tls.crt: {{ $cert.Cert | b64enc }}
tls.key: {{ $cert.Key | b64enc }}
ca.crt: {{ $ca.Cert | b64enc }}
{{- end }}
{{- end }}

{{/*
The default preset of each topology, as YAML (read it with fromYaml): a map
from the topology to the name of the ClusterInstancePreset the chart renders
for the enabled preset marked default: true. Fails the render when a default
preset names no topology, or when two are the default for one topology:
clients pick the default preset by provider and topology.
*/}}
{{- define "provider-percona-xtradb-cluster.defaultPresets" -}}
{{- $defaults := dict }}
{{- $names := dict }}
{{- range $preset := .Values.presets }}
{{- if and $preset.enabled $preset.default }}
{{- $topology := dig "topology" "type" "" ($preset.spec | default dict) }}
{{- if not $topology }}
{{- fail (printf "preset %s is a default preset but sets no spec.topology.type: clients pick the default by provider and topology, so a default preset must name its topology" $preset.name) }}
{{- end }}
{{- if hasKey $names $topology }}
{{- fail (printf "presets %s and %s are both the default for topology %q: set default on at most one" (get $names $topology) $preset.name $topology) }}
{{- end }}
{{- $_ := set $names $topology $preset.name }}
{{- $_ := set $defaults $topology (printf "%s-%s" $.Values.provider.shortName $preset.name) }}
{{- end }}
{{- end }}
{{- toYaml $defaults }}
{{- end }}
