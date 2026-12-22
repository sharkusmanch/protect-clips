# Add or ignore a camera

A camera that is in neither list is **held**: its events count as missing with the reason `camera_held`, and
nothing of it is saved.

1. Get its ID. `/status` lists every camera with its state, and so does `protect-clips check`.
2. Put the ID in one of the two [settings](../reference/settings.md):
   - `CAMERAS` to save its clips;
   - `IGNORE_CAMERAS` never to save them. The service then no longer shows its name anywhere.
3. Restart the service. An ID that is malformed or in both lists stops it with a message.

For a camera you add, the first full check after the start also fetches what Protect still has from the last
31 days.

To stop saving a camera, move its ID from `CAMERAS` to `IGNORE_CAMERAS`. Clips that are already in the archive
stay there; delete them with rclone if you want them gone, and restart the service afterwards, because it does
not believe a [suddenly smaller archive](../explanation/how-it-knows-what-is-missing.md#when-an-answer-is-not-believed).
