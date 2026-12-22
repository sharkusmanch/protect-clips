# Metrics

All names start with `protect_clips_`. Names ending in `_total` count since the last start; the others show the
current state. `camera` is the camera's folder name in the archive. Excluded cameras are counted, never named.

## Is it working?

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `last_success_timestamp_seconds` | gauge | `check` | When each check last succeeded, 0 if not since the start. `fast`, `full`, `listing` or, unless it is off, `purge` |
| `check_duration_seconds` | gauge | `check` | How long its last run took |
| `protect_up` | gauge | | 1 if the last call to Protect worked |
| `archive_up` | gauge | | 1 if the last call to the archive's remote worked |
| `protect_requests_total` | counter | `call`, `code` | Requests to Protect. Code 0 means no answer |
| `certificate_match` | gauge | | 0 after Protect presented another certificate |
| `certificate_expiry_timestamp_seconds` | gauge | | When the pinned certificate expires |

## Is anything missing?

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `missing` | gauge | `camera`, `reason` | Events without a verified clip, and as `lowres` those saved in low resolution that may still be replaced |
| `oldest_missing_age_seconds` | gauge | `camera` | Age of the oldest one, not counting `too_long`, `never_ended`, `camera_held` and `lowres`. From the event's end or from when it was first seen, whichever is later |
| `lost` | gauge | `camera` | Events recorded in the archive as impossible to save |

Reasons: `waiting`, `download`, `short`, `lowres`, `upload`, `verify`, `too_long`, `never_ended`, `camera_held`.

## What happened to each event?

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `events_seen_total` | counter | `camera`, `type` | Wanted events that ended and were not in the archive yet |
| `events_excluded_total` | counter | `reason` | Events left out on purpose, those of the last 31 days again after a restart: `camera`, `event_type` or `detection_type`. Also `no_camera`: footage that names no camera, which fails the check |
| `downloaded_total` | counter | `camera` | Clips downloaded |
| `uploaded_total` | counter | `camera` | Clips uploaded |
| `verified_total` | counter | `camera` | Clips that passed every check |
| `failures_total` | counter | `camera`, `stage`, `reason` | Failed attempts, below |
| `downloaded_bytes_total` | counter | | Bytes from Protect |
| `uploaded_bytes_total` | counter | | Bytes to the archive |

| Stage | Reasons |
|---|---|
| `download` | `certificate`, `connection`, `disk`, `login`, `not_video`, `status`, `timeout`, `truncated`, `unreadable` |
| `short` | `short` |
| `upload` | `rclone`, `timeout` |
| `verify` | `rclone`, `timeout` |

## How fast?

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `event_to_verified_seconds` | histogram | `lane` | From an event's end to its first verified clip. `backfill` if it was found over 6 hours after its end, otherwise `live` |
| `export_duration_seconds` | histogram | | Time to download a clip |
| `upload_duration_seconds` | histogram | | Time to upload and check a clip |

## Is the footage good?

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `short_total` | counter | `camera` | Clips saved although shorter than their event |
| `lowres_total` | counter | `camera` | Clips kept below the camera's resolution. Counted when no better one is expected any more: at once if the event is over a day old, otherwise a day after it |
| `unknown_type_total` | counter | `type` | Events of a type this version does not know. They are saved |

## Cameras and archive

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `cameras` | gauge | `state` | Cameras Protect lists: `approved`, `excluded`, `held`. Also `missing`: approved, but not listed |
| `last_event_timestamp_seconds` | gauge | `camera` | End of the newest wanted event |
| `last_verified_timestamp_seconds` | gauge | `camera` | End of the newest event with a verified clip |
| `archive_files` | gauge | `folder` | Files in the archive. `folder` is `new`, or `old` for the one in [`RCLONE_LEGACY_ROOT`](settings.md) |
| `archive_bytes` | gauge | `folder` | Their size |
| `archive_oldest_timestamp_seconds` | gauge | `folder` | Start of the oldest event in the archive |
| `purged_total` | counter | `folder` | Files deleted because of their age |

The usual `go_*` and `process_*` metrics are there too.
