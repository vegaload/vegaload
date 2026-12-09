{{- define "vegaload.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "vegaload.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 50 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 50 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 50 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "vegaload.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/name: {{ include "vegaload.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "vegaload.image" -}}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) -}}
{{- end -}}

{{/*
The host of run.target, for -allow-target. A target may be a URL
(http://host:8080/x) or a bare host:port, so a bare one gets a scheme first.
*/}}
{{- define "vegaload.targetHost" -}}
{{- $t := .Values.run.target -}}
{{- if not (contains "://" $t) -}}{{- $t = printf "scheme://%s" $t -}}{{- end -}}
{{- (urlParse $t).hostname -}}
{{- end -}}

{{/*
Checks the values once, for every template.
*/}}
{{- define "vegaload.validate" -}}
{{- $r := .Values.run -}}
{{- $workers := int .Values.distributed.workers -}}
{{- if and .Values.scenario (or $r.target $r.protocol) -}}
{{- fail "Set a scenario (--set-file scenario=...) or run.target with run.protocol, not both." -}}
{{- end -}}
{{- if and (not .Values.scenario) (or (not $r.target) (not $r.protocol)) -}}
{{- fail "Nothing to run. Set run.target and run.protocol, or give a scenario with --set-file scenario=./your.vl.js" -}}
{{- end -}}
{{- if lt (int .Values.distributed.workers) 0 -}}
{{- fail "distributed.workers must be 0 (one pod) or more." -}}
{{- end -}}
{{- if and (gt $workers 1) (or (eq $r.executor "constant-arrival-rate") (eq $r.executor "ramping-arrival-rate")) (lt (int $r.maxVUs) $workers) -}}
{{- fail "run.maxVUs must be at least distributed.workers for a split arrival-rate test." -}}
{{- end -}}
{{- if and $r.abortOnBreach (not $r.thresholds) -}}
{{- fail "run.abortOnBreach needs run.thresholds." -}}
{{- end -}}
{{- end -}}

{{/* distributed is true when the test is split across worker pods. */}}
{{- define "vegaload.distributed" -}}
{{- if gt (int .Values.distributed.workers) 0 -}}true{{- end -}}
{{- end -}}

{{/* The name shared by the token Secret and the workers' headless Service. */}}
{{- define "vegaload.coordinatorName" -}}
{{- printf "%s-ctl-%d" (include "vegaload.fullname" .) (int .Release.Revision) -}}
{{- end -}}

{{/* The workers' Job name. Its pods are named after it and their index. */}}
{{- define "vegaload.workersJob" -}}
{{- printf "%s-%d-workers" (include "vegaload.fullname" .) (int .Release.Revision) -}}
{{- end -}}

{{/* The address of every worker, one -worker flag each, as a YAML list. */}}
{{- define "vegaload.workerFlags" -}}
{{- $job := include "vegaload.workersJob" . -}}
{{- $svc := include "vegaload.coordinatorName" . -}}
{{- range $i := until (int .Values.distributed.workers) }}
- -worker
- {{ printf "http://%s-%d.%s.%s.svc:%d" $job $i $svc $.Release.Namespace (int $.Values.distributed.port) | quote }}
{{- end }}
{{- end -}}

{{/*
The arguments for `vegaload run`, one per line as a YAML list. The same flags
a person would type: see `vegaload run -h`. -audit-log goes to /tmp, the only
folder the pod can write to. -no-report: the summary in the log is the result.
Called with (dict "root" $ "worker" true) for a worker of a distributed test:
the worker takes its segment from its pod index, waits paused for the
controller, and the thresholds go to the controller.
*/}}
{{- define "vegaload.args" -}}
{{- $root := .root -}}
{{- $r := $root.Values.run -}}
- run
- -no-open
- -no-report
- -trigger
- k8s
- -audit-log
- /tmp/vegaload-audit.log
{{- with $r.executor }}
- -executor
- {{ . | quote }}
{{- end }}
{{- if gt (int $r.vus) 0 }}
- -vus
- {{ int $r.vus | quote }}
{{- end }}
{{- with $r.duration }}
- -duration
- {{ . | quote }}
{{- end }}
{{- with $r.stages }}
- -stages
- {{ . | quote }}
{{- end }}
{{- if gt (float64 $r.rate) 0.0 }}
- -rate
- {{ $r.rate | quote }}
{{- end }}
{{- if gt (int $r.maxVUs) 0 }}
- -max-vus
- {{ int $r.maxVUs | quote }}
{{- end }}
{{- if .worker }}
- -segment
- {{ printf "env:JOB_COMPLETION_INDEX/%d" (int $root.Values.distributed.workers) | quote }}
- -paused
- -control
- {{ printf ":%d" (int $root.Values.distributed.port) | quote }}
- -hold
- {{ $root.Values.distributed.hold | quote }}
{{- else }}
{{- range $r.thresholds }}
- -threshold
- {{ . | quote }}
{{- end }}
{{- if $r.abortOnBreach }}
- -abort-on-breach
{{- end }}
{{- end }}
{{- $allow := $r.allowTargets }}
{{- if $r.target }}{{- $allow = append $allow (include "vegaload.targetHost" $root) }}{{- end }}
{{- range ($allow | uniq | sortAlpha) }}
- -allow-target
- {{ . | quote }}
{{- end }}
{{- if $r.target }}
- -target
- {{ $r.target | quote }}
- -protocol
- {{ $r.protocol | quote }}
{{- else }}
- {{ printf "/scenario/%s" $root.Values.scenarioFileName | quote }}
{{- end }}
{{- end -}}

{{/* The arguments for `vegaload coordinate`. */}}
{{- define "vegaload.coordinatorArgs" -}}
{{- $r := .Values.run -}}
- coordinate
{{- include "vegaload.workerFlags" . }}
- -ready-timeout
- {{ .Values.distributed.readyTimeout | quote }}
- -start-delay
- {{ .Values.distributed.startDelay | quote }}
{{- range $r.thresholds }}
- -threshold
- {{ . | quote }}
{{- end }}
{{- if $r.abortOnBreach }}
- -abort-on-breach
{{- end }}
{{- end -}}

{{/*
A pod template for one role: "single" (the whole test in one pod), "worker"
or "coordinator". Called with (dict "root" $ "role" "worker").
*/}}
{{- define "vegaload.podTemplate" -}}
{{- $root := .root -}}
{{- $role := .role -}}
metadata:
  labels:
    app.kubernetes.io/name: {{ include "vegaload.name" $root }}
    app.kubernetes.io/instance: {{ $root.Release.Name }}
    app.kubernetes.io/component: {{ $role }}
    vegaload.io/revision: {{ $root.Release.Revision | quote }}
  {{- with $root.Values.podAnnotations }}
  annotations:
    {{- toYaml . | nindent 4 }}
  {{- end }}
spec:
  restartPolicy: Never
  {{- if eq $role "worker" }}
  # With the headless Service, each worker answers at
  # <job>-<index>.<service>, which the controller is given up front.
  subdomain: {{ include "vegaload.coordinatorName" $root }}
  {{- end }}
  {{- with $root.Values.serviceAccountName }}
  serviceAccountName: {{ . }}
  {{- end }}
  {{- with $root.Values.imagePullSecrets }}
  imagePullSecrets:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    runAsGroup: 65532
    # Makes the /tmp emptyDir writable by this user. Without it the
    # volume is owned by root and the audit log cannot be written.
    fsGroup: 65532
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: vegaload
      image: {{ include "vegaload.image" $root | quote }}
      imagePullPolicy: {{ $root.Values.image.pullPolicy }}
      args:
        {{- if eq $role "coordinator" }}
        {{- include "vegaload.coordinatorArgs" $root | nindent 8 }}
        {{- else }}
        {{- include "vegaload.args" (dict "root" $root "worker" (eq $role "worker")) | nindent 8 }}
        {{- end }}
      env:
        - name: HOME
          value: /tmp
        {{- if ne $role "single" }}
        - name: VEGALOAD_CONTROL_TOKEN
          valueFrom:
            secretKeyRef:
              name: {{ include "vegaload.coordinatorName" $root }}
              key: token
        {{- end }}
      {{- if eq $role "worker" }}
      ports:
        - name: control
          containerPort: {{ int $root.Values.distributed.port }}
      {{- end }}
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities:
          drop: ["ALL"]
      volumeMounts:
        - name: tmp
          mountPath: /tmp
        {{- if and $root.Values.scenario (ne $role "coordinator") }}
        - name: scenario
          mountPath: /scenario
          readOnly: true
        {{- end }}
      {{- $res := $root.Values.resources }}
      {{- if eq $role "coordinator" }}{{- $res = $root.Values.distributed.coordinatorResources }}{{- end }}
      {{- with $res }}
      resources:
        {{- toYaml . | nindent 8 }}
      {{- end }}
  volumes:
    - name: tmp
      emptyDir: {}
    {{- if and $root.Values.scenario (ne $role "coordinator") }}
    - name: scenario
      configMap:
        name: {{ include "vegaload.fullname" $root }}-scenario-{{ $root.Release.Revision }}
    {{- end }}
  {{- if and (eq $role "worker") $root.Values.distributed.spreadWorkers }}
  # Put workers on different nodes when the cluster can, so one node's CPU
  # or network is not the limit of the test.
  topologySpreadConstraints:
    - maxSkew: 1
      topologyKey: kubernetes.io/hostname
      whenUnsatisfiable: ScheduleAnyway
      labelSelector:
        matchLabels:
          app.kubernetes.io/instance: {{ $root.Release.Name }}
          app.kubernetes.io/component: worker
          vegaload.io/revision: {{ $root.Release.Revision | quote }}
  {{- end }}
  {{- with $root.Values.nodeSelector }}
  nodeSelector:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $root.Values.affinity }}
  affinity:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $root.Values.tolerations }}
  tolerations:
    {{- toYaml . | nindent 4 }}
  {{- end }}
{{- end -}}
