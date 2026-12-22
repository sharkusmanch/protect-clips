# Limits and intervals

| What | Value |
|---|---|
| Fast check: events that started in the last 6 hours | every minute |
| Full check: events of the last 31 days, one day per query | at the start, then every 6 hours; after a failure in 5 minutes, doubling up to 1 hour |
| Listing of the archive | at the start, then every hour; every minute after a failure |
| Camera list | every 10 minutes |
| From an event's end to its first download | at least 10 seconds |
| Downloads | one at a time, at most 10 a minute, newest event first. After a failure the one that waited longest is next |
| Longest event | 15 minutes, see [`MAX_EVENT_LENGTH`](settings.md) |
| Clip shorter than its event | up to 2 seconds are accepted, but at most half of the event; more is retried for 20 minutes and at least 5 times, then saved as `short` |
| Clip with under 90% of the camera's pixels, or of 1280x720 if Protect does not tell the camera's | saved as `lowres`. If the event ended less than a day ago, downloaded again after 1, 2, 4 minutes and so on until a better one replaces it |
| Pause after a failed attempt | 1 minute, doubling up to 1 hour |
| Pause between any uploads while the archive refuses them | 1 minute, doubling up to 15 minutes |
| Event that has not ended | reported as `never_ended` after 1 hour |
| Giving up | 29 days after the event if it was tried for a day, or 30 days after it if it was tried at all. Leaves a [`.lost.json`](file-names.md) record |
| Listing with fewer files than before | not believed if more than 20 files and over 5% are gone |
| Purge, if it is [on](../how-to/delete-old-clips.md) | after each start and then once a day, each time at most 500 files, the oldest first. A clip's age counts from the start of its event, a file of the older archive's from the end of its day in the last time zone |
| No purge | while the last listing, event query or full check failed, or our clock and Protect's differ by over 1 hour |
| Purge without success | when a file could not be deleted (the others still are; after 10 failures it gives up), more than 500 files are too old, or the older archive cannot be listed or has not one file named `camera/YYYY-MM-DD/file`. The next one is a day later, or after 1 hour if nothing could be deleted |
| Never purged | files whose names have no date, or one before 2012: a recorder whose clock was reset |
| Timeouts | query 30 s, download 5 min, listing 2 min, upload 7 min |
| File name | at most 143 bytes, which also fits after encryption by rclone |

A check fails, and is repeated, when an answer makes no sense: footage without a camera, an event with an
unusable ID, or not one finished event of the approved cameras in 31 days.

These events are left out on purpose:
- detections `alrmSpeak` and `alrmBabyCry`, unless something else was detected too;
- device and admin events such as `sensorOpened`, `access`, `update` and `disconnect`.

A type the service does not know is saved and counted in `unknown_type_total`.
