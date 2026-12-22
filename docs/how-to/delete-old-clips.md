# Delete old clips

The service keeps every clip until you turn the purge on.

1. Set how long to keep clips, and let the service only log what it would delete:

   ```sh
   PURGE=dry-run
   RETENTION_DAYS=365
   ```

2. Restart it and read the summary. It appears after the first full check, within minutes:

   ```sh
   docker logs protect-clips 2>&1 | grep -E '"msg":"purge"|"check":"purge"'
   ```

   Compare it with what you expect, because a mistake in `RETENTION_DAYS` shows only here:

   - `before`: everything that started earlier is too old
   - `too_old`: how many files that are
   - `newest`: the newest of them
   - `names_without_a_date`: files that are never deleted, because their names do not say how old they are

   A line with `"check":"purge"` instead is the reason why there is no list.
3. Read the list. It ends after 500 files, the most that one purge deletes, and begins with the oldest:

   ```sh
   docker logs protect-clips 2>&1 | grep '"msg":"would delete"'
   ```
4. Set `PURGE=on` and restart. From now on it deletes once a day, and logs every file.

On a remote with a trash folder, deleted clips go there first.

## Purge an older archive as well

Clips saved by another tool can be purged along with the service's own, if their files are named
`camera/YYYY-MM-DD/anything`. Set `RCLONE_LEGACY_ROOT` to that archive's folder. Nothing else is ever done to it.

[`protect-clips check`](../reference/commands-and-endpoints.md) shows how many files it finds there. The folder must be outside
`RCLONE_ROOT`; only the text of the two settings is compared, so take care with aliases. With `PURGE=off` it is still listed once a day, for the
[metrics](../reference/metrics.md) of folder `old`.

## Notice when it stops

A purge that cannot be sure deletes nothing, and one that is not finished is no success: see the
[limits](../reference/limits.md). This rule tells you after three days:

```yaml
- alert: ProtectClipsPurgeStopped
  expr: time() - max(max_over_time(protect_clips_last_success_timestamp_seconds{check="purge"}[7d])) > 259200
  for: 1h
```
