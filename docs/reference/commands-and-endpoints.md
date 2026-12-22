# Commands and endpoints

## Commands

| Command | What it does |
|---|---|
| `protect-clips` | Runs the service |
| `protect-clips check` | Lists the cameras, downloads the newest wanted clip, lists the archive and, if set, the older one. Saves nothing. The archives' folders must exist |
| `protect-clips accept <event id> --reason "..."` | Gives up on a missing clip. Needs the running service in the same container |
| `protect-clips version` | Prints the version |

Exit codes: 0 for success, 1 for a failure, 2 for wrong arguments.

## Port 8080

| Endpoint | Answer |
|---|---|
| `GET /metrics` | [Metrics](metrics.md) for Prometheus |
| `GET /livez` | 200, or 503 when the service has not finished any step for 10 minutes. Protect or the archive being down does not count |
| `GET /status` | JSON, below |

```json
{
  "missing": [
    {
      "event_id": "...", "camera": "Yard", "type": "smartDetectZone (person)",
      "start": "2025-12-21T18:04:23Z", "seconds": 15,
      "reason": "download", "attempts": 2, "last_error": "..."
    }
  ],
  "cameras": [{ "id": "...", "name": "Yard", "state": "approved" }]
}
```

Clips are sorted by start. `state` is `approved`, `held`, `excluded` or `missing`; an
excluded camera has no name. `missing` means approved, but not listed by Protect.

## Port 8081, loopback only

`POST /accept` with the form fields `event_id` and `reason`: 200, 400 when a field is missing, or 422 with the
reason why it was refused.
