# Limits and intervals

| What | Value |
|---|---|
| Fast check: events that started in the last 6 hours | every minute |
| Full check: events of the last 31 days, one day per query | at the start, then every 6 hours |
| Listing of the archive | at the start, then every hour; every minute after a failure |
| Camera list | every 10 minutes |
| From an event's end to its first download | at least 10 seconds |
| Downloads | one at a time, at most 10 a minute, newest event first |
| Longest event | 15 minutes, see [`MAX_EVENT_LENGTH`](settings.md) |
| Clip shorter than its event | up to 2 seconds are accepted; more is retried for 20 minutes, then saved as `short` |
| Pause after a failed attempt | 1 minute, doubling up to 1 hour |
| Giving up | 29 days after the event, and after at least a day of attempts. Leaves a [`.lost.json`](file-names.md) record |
| Listing with fewer files than before | not believed if over 5% are gone |
| Timeouts | query 30 s, download 5 min, listing 2 min, upload 7 min |

These events are left out on purpose:
- detections `alrmSpeak` and `alrmBabyCry`, unless something else was detected too;
- device and admin events such as `sensorOpened`, `access`, `update` and `disconnect`.

A type the service does not know is saved and counted in `unknown_type_total`.
