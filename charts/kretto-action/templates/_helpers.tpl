{{/*
Assembles the image string from parts: <registry>/<repository>[:<tag>][@<digest>].
Input: a dict with registry, repository, tag, digest (tag/digest are optional).
*/}}
{{- define "kretto.image" -}}
{{- $img := . | default dict -}}
{{- $registry := required "job.container.image.registry is required" $img.registry -}}
{{- $repository := required "job.container.image.repository is required" $img.repository -}}
{{- $tag := $img.tag | default "" -}}
{{- $digest := $img.digest | default "" -}}
{{- if and $tag (not (regexMatch `^(v|r)?[0-9]+(\.[0-9]+)*(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$` $tag)) -}}
{{- fail (printf "job.container.image.tag: %q is not a versioned tag (expected v1.2.3, r1.2.3 or 1.2.3)" $tag) -}}
{{- end -}}
{{- if and $digest (not (regexMatch `^sha256:[a-f0-9]{64}$` $digest)) -}}
{{- fail (printf "job.container.image.digest: %q must be sha256:<64 hex>" $digest) -}}
{{- end -}}
{{- if and (not $tag) (not $digest) -}}
{{- fail "job.container.image: set tag and/or digest (without them Kubernetes would pull latest)" -}}
{{- end -}}
{{- $image := printf "%s/%s" $registry $repository -}}
{{- if $tag -}}{{- $image = printf "%s:%s" $image $tag -}}{{- end -}}
{{- if $digest -}}{{- $image = printf "%s@%s" $image $digest -}}{{- end -}}
{{- $image -}}
{{- end -}}
