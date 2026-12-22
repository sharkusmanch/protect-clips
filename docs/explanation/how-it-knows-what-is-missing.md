# How it knows what is missing

Most backup tools remember what they have done: a queue, a database, a "last seen" position. When that memory
is wrong, they report success and skip clips, and nobody notices until a clip is needed.

protect-clips remembers nothing. It asks Protect which events ended, asks the archive which files exist, and
subtracts one from the other. Whatever remains is missing, whether it is new, failed yesterday, or was lost by
a crash. The same comparison does the everyday work, the retries and the backfill.

## The file name is the proof

For this to work, a file in the archive must mean "this clip is good". So a clip gets its final name last:

1. It is downloaded, and the number of bytes must match what the console announced.
2. Its length is read from the MP4 header and compared with the event's.
3. It is uploaded to `incoming/`, and its size there is compared with the local file.
4. Only then is it moved to its final name.

A crash at any point leaves either no file or one in `incoming/`, never a half clip under a final name. This is
also why there is nothing to restore after losing the pod: the archive is the state.

The name carries the event's length because Protect sometimes extends an event later. When the event is longer
than the name says, the clip is fetched again, and the old one is deleted after the new one is in place. If the new
one is `short` or `lowres`, both stay.

## When an answer is not believed

The dangerous failure is not an error but a wrong "nothing". Some rules follow from that:

- An empty or failed event list never removes a clip from the missing ones. Only an answer about that very event
  does.
- When Protect cuts a list off at its limit, the period is split and asked again. A cut-off list is never used.
- A listing of the archive that lost over 5% of its files is thrown away. Otherwise one bad answer would have the
  service fetch everything again. The other side of this: after deleting many files on purpose, restart the
  service.
- When Protect lists not one finished event in 31 days, or footage without a camera, the check fails. It is far
  more likely that an update changed the API, or that the account lost its rights, than that nothing happened.

Nothing is fetched before the first good listing, because until then everything would look missing.

## Why two checks

The query for events selects by **start** time. The fast check looks back 6 hours, far longer than any event it
may fetch, so an event cannot slip through by ending late. The full check covers everything else: long outages, a
camera that was just approved, and events that Protect changed days later.

A full check of 31 days asks one day at a time, with pauses, because consoles are small computers that are
recording video at the same time. The limit of ten downloads a minute has the same reason.

## When the other side is down

If Protect or the archive does not answer, no clip is tried. Otherwise an outage would use up the retries of every
clip and hit the console just when it struggles. `/livez` stays green, because restarting the service cannot fix
someone else's outage; the metrics show it instead.
