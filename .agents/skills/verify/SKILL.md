---
name: verify
description: Run the repository's build and tests before opening or updating a pull request, and report the results.
---

# Verify

1. Run the build and test pipeline from the repository root:

   ```
   gcloud builds submit --config hack/cloudbuild.yaml .
   ```

   It regenerates code from the proto files, checks formatting, runs `go vet`, runs the Go tests against a real PostgreSQL, builds the image, runs the conformance suite against a running store on each backend, and checks the Python client.
2. If the pipeline changed generated files or `go.mod` and `go.sum`, copy them back from the bucket it uploads to and include them in the change.
3. If the change affects the manifests or runtime behavior, install it on a cluster and run the conformance command as described in `docs/trajectory-store.md`.
4. Report each command with its result, and the summary line of each conformance run: the profile and how many requirements passed, failed and were not checked. Say plainly which checks failed and which could not run. Do not describe a change as verified unless the check was actually run.
