# Run it in Kubernetes

You need an rclone configuration for your remote, the console's
[certificate fingerprint](renew-the-certificate-fingerprint.md) and the IDs of your cameras (`check` lists
them, see step 3).

1. Create the secrets:

   ```sh
   kubectl create secret generic rclone --from-file=rclone.conf
   kubectl create secret generic protect-clips --from-literal=UFP_USERNAME=... --from-literal=UFP_PASSWORD=...
   ```

2. Apply this Deployment with your own values:

   ```yaml
   apiVersion: apps/v1
   kind: Deployment
   metadata:
     name: protect-clips
   spec:
     replicas: 1
     strategy: { type: Recreate } # never two at a time
     selector: { matchLabels: { app: protect-clips } }
     template:
       metadata: { labels: { app: protect-clips } }
       spec:
         automountServiceAccountToken: false
         securityContext:
           runAsNonRoot: true
           runAsUser: 10000
           runAsGroup: 10000
           fsGroup: 10000
           seccompProfile: { type: RuntimeDefault }
         containers:
           - name: protect-clips
             image: ghcr.io/sharkusmanch/protect-clips:0.1.0 # better: pin the digest too
             envFrom: [{ secretRef: { name: protect-clips } }]
             env:
               - { name: UFP_ADDRESS, value: 192.0.2.1 }
               - { name: UFP_CERT_SHA256, value: "..." }
               - { name: CAMERAS, value: "..." }
               - { name: RCLONE_ROOT, value: "remote:/clips" }
             ports: [{ name: http, containerPort: 8080 }]
             livenessProbe: { httpGet: { path: /livez, port: http } }
             securityContext:
               allowPrivilegeEscalation: false
               readOnlyRootFilesystem: true
               capabilities: { drop: [ALL] }
             resources:
               requests: { cpu: 25m, memory: 128Mi }
               limits: { memory: 512Mi }
             volumeMounts:
               - { name: tmp, mountPath: /tmp }
               - { name: rclone, mountPath: /etc/rclone, readOnly: true }
         volumes:
           - { name: tmp, emptyDir: { sizeLimit: 5Gi } }
           - { name: rclone, secret: { secretName: rclone, defaultMode: 0440 } }
   ```

3. Test the settings from inside the pod. This saves nothing:

   ```sh
   kubectl exec deploy/protect-clips -- protect-clips check
   ```

4. Have Prometheus scrape `/metrics` on port 8080, and [set up alerts](alert-on-missing-clips.md).

If you restrict egress, allow the console on port 443, DNS, and whatever your remote needs.

To admit only images that this repository's release workflow built, verify the build attestation with the
subject `https://github.com/sharkusmanch/protect-clips/.github/workflows/release.yml@refs/tags/v*`.
