# Release a version

1. Make sure CI is green on `main`.
2. Tag the commit and push the tag:

   ```sh
   git tag v1.2.3 && git push origin v1.2.3
   ```

The release workflow refuses a tag that is not on `main`, runs all tests again, publishes
`ghcr.io/sharkusmanch/protect-clips` as `1.2.3` and `1.2`, attests the build and creates the GitHub release.
Nothing else may publish an image, because clusters admit only what this workflow built from a `v*` tag.

3. Verify the result:

   ```sh
   gh attestation verify oci://ghcr.io/sharkusmanch/protect-clips:1.2.3 --owner sharkusmanch
   ```

Changing the format of the [file names](../reference/file-names.md) means that existing clips are no longer
recognised and are fetched again. Don't do it in a minor version.
