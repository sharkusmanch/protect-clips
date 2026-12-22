# Save your first clip

In this tutorial you run protect-clips on your own computer and watch it save clips into a local folder.
At the end you will have a folder of checked clips and a page that says nothing is missing. Nothing on the
console changes.

You need Docker, `openssl`, a UniFi console with Protect that this computer can reach, and a **local**
account on it that can view the cameras.

## 1. Make a place for the clips

```sh
mkdir -p protect-clips/archive && cd protect-clips
touch rclone.conf
```

The empty `rclone.conf` is right: a local folder needs no rclone remote.

## 2. Get the certificate's fingerprint

Replace `192.0.2.1` with your console's address, here and below.

```sh
openssl s_client -connect 192.0.2.1:443 </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256
```

You see a line like `sha256 Fingerprint=AB:CD:...`. The part after `=` goes into the settings.

## 3. Write the settings

Create a file called `settings.env`. The camera ID is made up for now.

```sh
UFP_ADDRESS=192.0.2.1
UFP_USERNAME=your-local-account
UFP_PASSWORD=its-password
UFP_CERT_SHA256=AB:CD:...
CAMERAS=000000000000000000000000
RCLONE_ROOT=/archive
```

## 4. Find your cameras

```sh
run() {
  docker run --rm --name protect-clips --user "$(id -u):$(id -g)" --env-file settings.env \
    -v "$PWD/rclone.conf:/etc/rclone/rclone.conf:ro" -v "$PWD/archive:/archive" --tmpfs /tmp:mode=1777 \
    "$@"
}
run ghcr.io/sharkusmanch/protect-clips:0.1 check
```

It lists every camera as `held`, followed by its ID and name, and the made-up one as `missing`. It ends with
`no wanted event in the last 7 days`. All of that is expected, because you have not approved a real camera yet.

Copy the ID of a camera that sees some movement and put it in `settings.env` as `CAMERAS`.

## 5. Check again

```sh
run ghcr.io/sharkusmanch/protect-clips:0.1 check
```

Your camera is now `approved`. The last lines show a clip that was downloaded and measured, an archive of `0
files`, and `nothing was uploaded`.

## 6. Start it

```sh
run -p 127.0.0.1:8080:8080 ghcr.io/sharkusmanch/protect-clips:0.1
```

After about half a minute a line with `"msg":"saved"` appears, and then another every few seconds, newest
clip first. It is working through the last 31 days.

## 7. See what is missing

Open a second terminal in the same folder:

```sh
curl -s http://127.0.0.1:8080/status
find archive -name '*.mp4'
```

`missing` gets shorter while the list of files gets longer. Open one of the files: it is the clip from
Protect, named after its time, its kind and its event.

Stop the service with Ctrl+C and start it again as in step 6. It does not download the same clips twice,
because it reads the names in the archive.

## Next

- [Run it in Kubernetes](../how-to/run-in-kubernetes.md) with a real remote.
- Read [how it knows what is missing](../explanation/how-it-knows-what-is-missing.md).
