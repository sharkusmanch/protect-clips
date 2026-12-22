# protect-clips

Backs up UniFi Protect event clips to any rclone remote, and proves that it did.

It compares the events Protect has finished with the clips in the archive once a minute, and fetches
whatever is missing. A clip counts as saved only after its length, resolution and uploaded size have
been checked. Anything missing is a metric, so a silent failure is not possible by design.

- No database: the archive's file names are the state.
- The UDM's certificate is pinned.
- Only cameras you approve are backed up. A new camera is held and reported.

Work in progress. This uses Protect's private API, because the official one cannot export clips.
