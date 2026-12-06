{{/*
SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
SPDX-License-Identifier: EUPL-1.2
*/}}

{{- define "snatcharr.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "snatcharr.fullname" -}}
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

{{- define "snatcharr.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "snatcharr.labels" -}}
helm.sh/chart: {{ include "snatcharr.chart" . }}
app.kubernetes.io/name: {{ include "snatcharr.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: snatcharr
{{- end -}}

{{/* Selector labels for one component: pass (dict "root" . "component" "api") */}}
{{- define "snatcharr.selectorLabels" -}}
app.kubernetes.io/name: {{ include "snatcharr.name" .root }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{- define "snatcharr.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "snatcharr.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{- define "snatcharr.secretName" -}}
{{- default (printf "%s-secrets" (include "snatcharr.fullname" .)) .Values.secrets.existingSecret -}}
{{- end -}}

{{- define "snatcharr.dbClusterName" -}}
{{- printf "%s-db" (include "snatcharr.fullname" .) -}}
{{- end -}}

{{/* Secret + key that hold APP_DB_DSN. */}}
{{- define "snatcharr.dbSecretName" -}}
{{- if .Values.postgres.cnpg.enabled -}}
{{- printf "%s-app" (include "snatcharr.dbClusterName" .) -}}
{{- else -}}
{{- required "postgres.external.dsnSecretRef.name is required when postgres.cnpg.enabled=false" .Values.postgres.external.dsnSecretRef.name -}}
{{- end -}}
{{- end -}}

{{- define "snatcharr.dbSecretKey" -}}
{{- if .Values.postgres.cnpg.enabled -}}uri{{- else -}}{{ .Values.postgres.external.dsnSecretRef.key }}{{- end -}}
{{- end -}}

{{/*
Oldest image release the templates work with, per component, as a semver constraint. Raise it
in the same change that makes a template depend on something an image did not always have.
Worker: /livez from 0.1.6 (#201), /readyz after 0.2.1 (#329). A chart with the worker probes
and a worker image older than that restarts or never turns ready. API: the
migrate-deployment-strategy hook subcommand from 0.9.0 (#1359); an older image would start the
server in the hook Job instead and fail the upgrade at the Job deadline.
*/}}
{{- define "snatcharr.minImageVersion" -}}
{{- get (dict "api" ">=0.9.0-0" "worker" ">0.2.1") . -}}
{{- end -}}

{{/*
snatcharr.image renders repository:tag for one component: pass (dict "root" . "component" "api").
An empty tag takes the chart's appVersion. A pinned release tag (0.2.1, v0.2.1, 0.2, with or
without a pre-release, build or @digest suffix) older than snatcharr.minImageVersion fails the
render; any other pinned tag (a branch or commit build) is not a release and is not compared.
`latest`, with or without @digest, fails the render: it stopped moving at 0.8.1, so it would pair
these templates with 0.8.1 images and hide the version this check compares.
*/}}
{{- define "snatcharr.image" -}}
{{- $image := get .root.Values.image .component -}}
{{- $tag := $image.tag | default "" | toString -}}
{{- if $tag -}}
{{- if eq (first (splitList "@" $tag)) "latest" -}}
{{- fail (printf "image.%s.tag: latest stopped moving at 0.8.1; leave the tag empty for appVersion %s, or pin a release such as 0.8.1@sha256:<digest> (https://lusoris.github.io/SnatchArr/deployment/#migrate-off-latest)" .component .root.Chart.AppVersion) -}}
{{- end -}}
{{- $core := regexFind "^v?[0-9]+(\\.[0-9]+){1,2}" (first (splitList "@" $tag)) -}}
{{- $min := include "snatcharr.minImageVersion" .component -}}
{{- if and $core (not (semverCompare $min (trimPrefix "v" $core))) -}}
{{- fail (printf "image.%s.tag: %s is older than this chart supports (%s); use a newer image or leave the tag empty for appVersion %s" .component $tag $min .root.Chart.AppVersion) -}}
{{- end -}}
{{- end -}}
{{- printf "%s:%s" $image.repository (default .root.Chart.AppVersion $tag) -}}
{{- end -}}

{{- define "snatcharr.apiImage" -}}
{{- include "snatcharr.image" (dict "root" . "component" "api") -}}
{{- end -}}

{{/*
snatcharr.apiStrategyMigration prints "true" when the rendered API image carries the
migrate-deployment-strategy subcommand (#1359): any non-empty image.api.tag (a pinned release tag
below snatcharr.minImageVersion already fails in snatcharr.image; a non-release build tag is not a
release), or an empty tag when Chart.AppVersion satisfies snatcharr.minImageVersion for api.
*/}}
{{- define "snatcharr.apiStrategyMigration" -}}
{{- $tag := ((.Values.image).api).tag | default "" | toString -}}
{{- if $tag -}}
true
{{- else if semverCompare (include "snatcharr.minImageVersion" "api") (trimPrefix "v" (.Chart.AppVersion | toString)) -}}
true
{{- end -}}
{{- end -}}

{{- define "snatcharr.workerImage" -}}
{{- include "snatcharr.image" (dict "root" . "component" "worker") -}}
{{- end -}}

{{- define "snatcharr.apiServiceName" -}}
{{- printf "%s-api" (include "snatcharr.fullname" .) -}}
{{- end -}}

{{/*
snatcharr.metricsPort is the api /metrics port. Values reused from chart 0.5.5 or older
(helm upgrade --reuse-values) have no metricsPort key; the default keeps the port from rendering
as 0.
*/}}
{{- define "snatcharr.metricsPort" -}}
{{- .Values.api.service.metricsPort | default 9464 -}}
{{- end -}}

{{/*
snatcharr.arrEgressRules renders the *arr egress rules, or nothing when there is no peer (an
empty `to` would allow every destination, #120).

The first rule allows every port: an ipBlock per networkPolicy.arrCidrs entry, then each
networkPolicy.arrPeers entry without `ports`. An arrPeers entry with `ports` gets a rule of its
own that allows those ports only (#145).

An IPv4 CIDR that contains the cloud metadata address 169.254.169.254 excludes it. Kubernetes
accepts an `except` only as a strict subset of its `cidr`, so a CIDR that does not contain the
address (10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16) gets no `except`, and a /32 on the address
itself is refused. An IPv6 CIDR cannot contain it and gets none either.
*/}}
{{/*
Egress of the API to public HTTPS: TCP 443 to every IPv4 and IPv6 address outside
networkPolicy.publicHttpsEgress.except. Renders nothing when the toggle is off.
*/}}
{{- define "snatcharr.publicHttpsEgressRule" -}}
{{- $cfg := .Values.networkPolicy.publicHttpsEgress -}}
{{- if $cfg.enabled -}}
{{- $v4 := list -}}
{{- $v6 := list -}}
{{- range $cfg.except -}}
{{- if contains ":" . -}}{{- $v6 = append $v6 . -}}{{- else -}}{{- $v4 = append $v4 . -}}{{- end -}}
{{- end -}}
{{- $v4block := dict "cidr" "0.0.0.0/0" -}}
{{- if $v4 -}}{{- $_ := set $v4block "except" $v4 -}}{{- end -}}
{{- $v6block := dict "cidr" "::/0" -}}
{{- if $v6 -}}{{- $_ := set $v6block "except" $v6 -}}{{- end -}}
{{- $to := list (dict "ipBlock" $v4block) (dict "ipBlock" $v6block) -}}
{{- toYaml (list (dict "to" $to "ports" (list (dict "port" 443 "protocol" "TCP")))) -}}
{{- end -}}
{{- end -}}

{{- define "snatcharr.arrEgressRules" -}}
{{- $meta := 0 -}}
{{- range list 169 254 169 254 -}}{{- $meta = add (mul $meta 256) . -}}{{- end -}}
{{- $peers := list -}}
{{- range .Values.networkPolicy.arrCidrs -}}
{{- $peer := dict "cidr" . -}}
{{- if not (contains ":" .) -}}
{{- $parts := splitList "/" . -}}
{{- $bits := 32 -}}
{{- if eq (len $parts) 2 -}}{{- $bits = atoi (index $parts 1) -}}{{- end -}}
{{- $net := 0 -}}
{{- range splitList "." (index $parts 0) -}}{{- $net = add (mul $net 256) (atoi .) -}}{{- end -}}
{{- $scale := 1 -}}
{{- range until (int (sub 32 $bits)) -}}{{- $scale = mul $scale 2 -}}{{- end -}}
{{- if eq (div $net $scale) (div $meta $scale) -}}
{{- if eq $bits 32 -}}
{{- fail (printf "networkPolicy.arrCidrs: %s is the cloud metadata address, which egress never allows" .) -}}
{{- end -}}
{{- $_ := set $peer "except" (list "169.254.169.254/32") -}}
{{- end -}}
{{- end -}}
{{- $peers = append $peers (dict "ipBlock" $peer) -}}
{{- end -}}
{{- $scoped := list -}}
{{- range .Values.networkPolicy.arrPeers -}}
{{- if .ports -}}
{{- $scoped = append $scoped (dict "to" (list (omit . "ports")) "ports" .ports) -}}
{{- else -}}
{{- $peers = append $peers (omit . "ports") -}}
{{- end -}}
{{- end -}}
{{- $rules := $scoped -}}
{{- if $peers -}}{{- $rules = prepend $scoped (dict "to" $peers) -}}{{- end -}}
{{- if $rules -}}{{- toYaml $rules -}}{{- end -}}
{{- end -}}
