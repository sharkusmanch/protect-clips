# File names

    <camera>/<day>/<start> <length>s <kind>[ short][ lowres] [<event id>].mp4

For example:

    Yard/2025-12-21/2025-12-21T18-04-23Z 15s smartDetectZone (person) [0123456789abcdef01234567].mp4

| Part | Meaning |
|---|---|
| camera | The camera's name when the clip was saved. `/ \ : * ? " < > \|` and control characters become `_` |
| day, start | When the event started, in the time zone of [`TZ`](settings.md). `Z` is UTC; in any other zone the difference to UTC follows, as in `2025-12-21T10-04-23-0800` |
| length | The event's length in seconds, rounded up. The clip may be a few seconds longer |
| kind | Protect's event type, with what was detected in parentheses. If that gets too long, it ends in `more` |
| `short` | The footage is over 2 seconds shorter than the event |
| `lowres` | The footage has under 90% of the camera's pixels |
| event id | Protect's ID. It ties the file to the event |

**Don't rename these files.** Their names are how the service knows what it has. After a change of `TZ` the old
names stay as they are, and stay valid.

`.lost.json` instead of `.mp4` is a record that no footage could be saved, with `event_id`, `reason` and
`recorded_at`.

`incoming/` holds uploads that have not been checked yet. What is left there for over a day is deleted.
