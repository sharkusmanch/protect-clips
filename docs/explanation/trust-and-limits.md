# What it trusts, and what it cannot tell

## The console

UniFi consoles sign their own certificate, so the usual check of a name and an authority cannot work. Turning
verification off is the common way out, and it would hand the password to whatever answers at that address.
protect-clips compares the certificate with the one fingerprint you gave it, on every new connection and before
sending anything. The price is that a new certificate needs a [new setting](../how-to/renew-the-certificate-fingerprint.md).

## Cameras need a yes

A camera added to Protect may be in a bedroom. A list of cameras to exclude would upload its clips until somebody
remembers to extend the list, and a mistake there cannot be undone. So a camera needs your approval, and one you
have not decided about shows up as `held`. The approval is looked up twice: when an event is chosen, and again just
before the upload.

Event types work the other way round. An unknown type on an approved camera **is** saved, because there the greater
risk is that a Protect update renames something and footage is dropped without a trace.

## What the checks prove

A verified clip is complete, long enough and arrived in full. Two things remain:

- **The right time.** Nothing in the file says when it was recorded: the timestamp inside is the time of the export.
  If Protect delivered footage of another moment, no check could tell. The service lowers the risk by passing
  Protect's own numbers back unchanged, in milliseconds and without any time zone. To be sure, look at a few clips
  now and then.
- **Full quality.** Protect keeps full-quality footage for a limited time and afterwards still answers, with a small
  low-quality version. It also does so now and then in the first seconds after an event. Such a clip is saved, because
  it is better than none, and marked `lowres`. If its event is less than a day old, the service keeps asking and
  replaces it as soon as Protect has the full quality.

## The archive

Uploads rely on rclone, which compares checksums where the remote supports it, and on the size that is read back
afterwards. Encryption is up to you: point `RCLONE_ROOT` at a
[crypt remote](https://rclone.org/crypt/). File names then stay private as well, and names are longer after
encryption, which matters on remotes with a short limit.

Anyone who can write to the archive can fake its state, for example by creating an empty file with the right name.
The service protects against failures, not against somebody who has your remote's credentials.
