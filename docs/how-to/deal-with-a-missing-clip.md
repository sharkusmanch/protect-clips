# Deal with a missing clip

1. Open `/status` on port 8080. Each missing clip has a `reason`, the number of `attempts` and its
   `last_error`.
2. Act on the reason:

   | Reason | What to do |
   |---|---|
   | `waiting` | Nothing. It is in the queue. |
   | `download` | Look at `last_error`. Play the event in Protect: if it does not play there either, the footage is gone and you can give up on it (below). |
   | `short` | Nothing. The camera may still be sending the rest. After 20 minutes the clip is saved as it is. |
   | `lowres` | Nothing. Protect does not have the full-quality footage ready yet. After 20 minutes the clip is saved as it is. |
   | `upload`, `verify` | Check the remote: is it reachable, is there space left? |
   | `never_ended` | Protect still calls the event open after an hour. If it does not end by itself, give up on it. |
   | `too_long` | Raise `MAX_EVENT_LENGTH`, or give up on it. |
   | `camera_held` | [Decide about the camera](add-or-ignore-a-camera.md). |

Failed clips are tried again on their own, at the latest after an hour.

## Give up on a clip

```sh
kubectl exec deploy/protect-clips -- protect-clips accept <event id> --reason "the camera was offline"
```

The clip stops counting as missing. A small `.lost.json` file with your reason takes its place in the archive,
and the `lost` metric goes up. To undo it, delete that file and restart the service.
