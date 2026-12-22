# protect-clips

Copies UniFi Protect event clips to an [rclone](https://rclone.org) remote within minutes, checks each
one, and shows what is missing.

Once a minute it compares the events Protect has finished with the clips in the archive, and fetches the
difference. A clip counts as saved only after its length and its uploaded size have been checked. An event
without such a clip is a metric, so you can alert on it.

- **No database.** The archive's file names are the only state.
- **The console's certificate is pinned**, because it is self-signed.
- **Only cameras you approve are saved.** A camera you have not decided about is held and reported.

It works with any remote that rclone supports.

It uses Protect's private API, since the official one cannot export clips. A Protect update can break it, so
its checks treat an answer that makes no sense as a failure, not as "nothing to do".

## Documentation

**Learn**: [Save your first clip](docs/tutorials/save-your-first-clip.md), on your own computer.

**Do**
- [Run it in Kubernetes](docs/how-to/run-in-kubernetes.md)
- [Add or ignore a camera](docs/how-to/add-or-ignore-a-camera.md)
- [Alert on missing clips](docs/how-to/alert-on-missing-clips.md)
- [Deal with a missing clip](docs/how-to/deal-with-a-missing-clip.md)
- [Delete old clips](docs/how-to/delete-old-clips.md)
- [Renew the certificate fingerprint](docs/how-to/renew-the-certificate-fingerprint.md)
- [Release a version](docs/how-to/release-a-version.md)

**Look up**
- [Settings](docs/reference/settings.md)
- [Commands and endpoints](docs/reference/commands-and-endpoints.md)
- [Metrics](docs/reference/metrics.md)
- [File names](docs/reference/file-names.md)
- [Limits and intervals](docs/reference/limits.md)

**Understand**
- [How it knows what is missing](docs/explanation/how-it-knows-what-is-missing.md)
- [What it trusts, and what it cannot tell](docs/explanation/trust-and-limits.md)

## Development

    go test ./...

The archive tests need `rclone` on the `PATH` and are skipped without it.

Licensed under the [MIT licence](LICENSE).
