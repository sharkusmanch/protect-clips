# Alert on missing clips

Three Prometheus rules cover most of it: clips are missing, or nobody is looking.

```yaml
groups:
  - name: protect-clips
    rules:
      - alert: ProtectClipsMissing
        expr: max by (camera) (protect_clips_oldest_missing_age_seconds) > 1800
        for: 5m
      - alert: ProtectClipsNotChecking
        # max_over_time keeps the last good check across a restart
        expr: |
          time() - max(max_over_time(protect_clips_last_success_timestamp_seconds{check="fast"}[3h])) > 900
          or max(absent_over_time(protect_clips_last_success_timestamp_seconds{check="fast"}[3h]))
        for: 2m
      - alert: ProtectClipsFullCheckFailing # it finds what the other check cannot see
        expr: |
          time() - max(max_over_time(protect_clips_last_success_timestamp_seconds{check="full"}[1d])) > 43200
        for: 30m
```

The first run works through 31 days of clips, which can take hours. Silence `ProtectClipsMissing` for that
time.

Then add rules for what needs a decision or a look:

| Condition | Expression |
|---|---|
| A new camera is waiting for your decision | `protect_clips_cameras{state="held"} > 0` |
| An approved camera is gone | `protect_clips_cameras{state="missing"} > 0` |
| The console's certificate changed | `protect_clips_certificate_match == 0` |
| The archive cannot be listed | `time() - protect_clips_last_success_timestamp_seconds{check="listing"} > 10800` |
| An event is too long to be fetched, or never ended | `sum by (camera) (protect_clips_missing{reason=~"too_long\|never_ended"}) > 0` |
| Footage is short or in low resolution | `increase(protect_clips_short_total[1h]) > 0 or increase(protect_clips_lowres_total[1h]) > 0` |

All names are in the [metrics reference](../reference/metrics.md).
