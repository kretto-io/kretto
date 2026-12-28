# Artifact Hub repository metadata

These files confirm that the Artifact Hub repositories `kretto` and `kretto-action`
belong to this organization (the "Verified publisher" badge on the chart pages).
Each file is published once per OCI namespace as an OCI artifact tagged `artifacthub.io`;
the tag is not a chart version, so it does not show up as an installable version.

```bash
cd charts/artifacthub
oras login ghcr.io -u <user>   # PAT with write:packages
for c in kretto kretto-action; do
  oras push "ghcr.io/kretto-io/charts/${c}:artifacthub.io" \
    --config /dev/null:application/vnd.cncf.artifacthub.config.v1+yaml \
    "${c}.yml:application/vnd.cncf.artifacthub.repository-metadata.layer.v1.yaml"
done
```

Artifact Hub picks the file up on the next repository processing run (~30 min).
