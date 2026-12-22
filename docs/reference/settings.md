# Settings

All settings are environment variables. The service refuses to start on a mistake and lists all of them at
once.

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `UFP_ADDRESS` | yes | | The console's host name or address, with an optional port. Always HTTPS |
| `UFP_USERNAME` | yes | | A local account that can view the cameras |
| `UFP_PASSWORD` | yes | | Its password |
| `UFP_CERT_SHA256` | yes | | SHA-256 fingerprint of the console's certificate, in hex, with or without colons |
| `CAMERAS` | yes | | IDs of the cameras to save |
| `IGNORE_CAMERAS` | no | none | IDs of the cameras never to save |
| `RCLONE_ROOT` | yes | | The archive's folder, such as `remote:/clips`. Not a whole remote |
| `RCLONE_CONFIG_SOURCE` | no | `/etc/rclone/rclone.conf` | rclone's configuration. It is copied, so it may be read-only |
| `MAX_EVENT_LENGTH` | no | `15m` | Longer events are reported, not fetched. At most `1h` |

A camera ID is 24 lower-case hex characters. Separate several with commas, semicolons, spaces or new lines.

`TMPDIR` (default `/tmp`) must be writable and have room for one clip: about 400 MB for 15 minutes.

Other `RCLONE_*` variables are not passed on to rclone.
