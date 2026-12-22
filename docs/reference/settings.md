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
| `RCLONE_ROOT` | yes | | The archive's folder on any rclone remote, such as `remote:/clips`. A path without a remote is a local folder. A whole remote is refused |
| `RCLONE_CONFIG_SOURCE` | no | `/etc/rclone/rclone.conf` | rclone's configuration. It is copied, so it may be read-only. Changes that rclone makes to it are lost with a restart |
| `MAX_EVENT_LENGTH` | no | `15m` | Longer events are reported, not fetched. At most `1h`, but see the [timeouts](limits.md) |

A camera ID is 24 lower-case hex characters, or a UUID. Separate several with commas, semicolons, spaces or new lines.

`TMPDIR` (default `/tmp`) must be writable and have room for one clip: about 400 MB for 15 minutes.

Other `RCLONE_*` variables are not passed on to rclone, so a remote must be in the configuration file.

The remote must report file sizes and be able to move files, as nearly all do. Remotes that change their login
token with every use, such as Box, need a new one after a restart.
