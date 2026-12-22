# Renew the certificate fingerprint

Do this when `protect_clips_certificate_match` is 0. The service has stopped talking to the console and has
not sent it your password.

1. Find out why the certificate changed. A firmware update or a reset of the console is normal. If neither
   happened, something else may be answering at that address: stop here and look into it.
2. Read the new fingerprint **from a machine whose connection to the console you trust**:

   ```sh
   openssl s_client -connect <address>:443 </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256
   ```

3. Compare it with the one in the service's log line `it presented ...`. They must be the same.
4. Put it in `UFP_CERT_SHA256` and restart the service. Colons and upper case don't matter.

The clips of the time in between are fetched on their own.
