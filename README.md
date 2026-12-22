# protect-clips

Copies UniFi Protect event clips to an [rclone](https://rclone.org) remote within minutes, checks each
one, and shows what is missing.

Once a minute it compares the events Protect has finished with the clips in the archive, and fetches the
difference. A clip counts as saved only after its length and its uploaded size have been checked. An event
without such a clip is a metric, so you can alert on it.

- **No database.** The archive's file names are the only state.
- **The console's certificate is pinned**, because it is self-signed.
- **Only cameras you approve are saved.** A camera you have not decided about is held and reported.

It uses Protect's private API, since the official one cannot export clips. A Protect update can break it;
the metrics then show it.

## Settings

| Variable | Meaning |
|---|---|
| `UFP_ADDRESS` | The console's address, with an optional port |
| `UFP_USERNAME`, `UFP_PASSWORD` | A local account that can view the cameras |
| `UFP_CERT_SHA256` | SHA-256 fingerprint of the console's certificate (below) |
| `CAMERAS` | IDs of the cameras to save, separated by commas, spaces or new lines |
| `IGNORE_CAMERAS` | IDs of the cameras never to save |
| `RCLONE_ROOT` | The archive's folder, such as `remote:/clips` |
| `RCLONE_CONFIG_SOURCE` | rclone's configuration, `/etc/rclone/rclone.conf` by default. May be read-only |
| `MAX_EVENT_LENGTH` | Longer events are reported instead of saved. `15m` by default, `1h` at most |

The certificate's fingerprint:

    openssl s_client -connect <address>:443 </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256

`protect-clips check` tests all settings: it lists the cameras with their IDs, downloads one clip and lists
the archive, and saves nothing. The archive's folder must exist for it; the service creates it.

The service needs a writable temporary folder with room for one clip (`TMPDIR`, `/tmp` by default). Run one
instance only.

## File names

    <camera>/2025-12-21/2025-12-21T18-04-23Z 15s smartDetectZone (person) [<event id>].mp4

Times are UTC, and the length is the event's. ` short` or ` lowres` before the ID marks footage that is
shorter than the event or below the camera's resolution. Don't rename the files: their names are how the
service knows what it has.

## Missing clips

Failed clips are retried for as long as Protect may still have the footage, with growing pauses up to an
hour. `/status` lists every missing clip with its last error. To give up on one:

    protect-clips accept <event id> --reason "the camera was offline"

That leaves a small `.lost.json` record in the archive. Events that are still missing after 29 days get one
too.

If a listing of the archive shows over 5% fewer files than before, it is not believed and nothing changes.
After removing files on purpose, restart the service.

## Endpoints

On port 8080: `/metrics` (all names start with `protect_clips_`), `/livez` (fails when the worker has been
stuck for 10 minutes, but not when Protect or the archive is down) and `/status`. On loopback port 8081:
`POST /accept`, for the command above.

## Development

    go test ./...

The archive tests need `rclone` on the `PATH` and are skipped without it. A `v*` tag on `main` runs all tests
again and publishes `ghcr.io/sharkusmanch/protect-clips` with a build attestation:

    gh attestation verify oci://ghcr.io/sharkusmanch/protect-clips:<version> --owner sharkusmanch
