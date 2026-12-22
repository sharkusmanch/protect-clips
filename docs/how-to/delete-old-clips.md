# Delete old clips

The service keeps every clip until you turn the purge on.

1. Set how long to keep clips, and let the service only log what it would delete:

   ```sh
   PURGE=dry-run
   RETENTION_DAYS=365
   ```

2. Restart it and read the list. The purge runs after the first full check, within minutes:

   ```sh
   docker logs protect-clips 2>&1 | grep '"msg":"would delete"'
   ```

   At most 500 files are listed, the oldest first. The line `"msg":"purge"` has their number.
3. Set `PURGE=on` and restart. From now on it deletes once a day, and logs every file.

On a remote with a trash folder, deleted clips go there first.

## Purge an older archive as well

Clips saved by another tool can be purged along with the service's own, if their files are named
`camera/YYYY-MM-DD/anything`. Set `RCLONE_LEGACY_ROOT` to that archive's folder. Nothing else is ever done to it.

It must be outside `RCLONE_ROOT`. With `PURGE=off` it is still listed once a day, for the
[metrics](../reference/metrics.md) of folder `old`.

## Notice when it stops

A purge that cannot be sure deletes nothing and tries again after an hour: see the
[limits](../reference/limits.md). This rule tells you after three days:

```yaml
- alert: ProtectClipsPurgeStopped
  expr: time() - max(max_over_time(protect_clips_last_success_timestamp_seconds{check="purge"}[7d])) > 259200
  for: 1h
```
