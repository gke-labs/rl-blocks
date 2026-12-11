---
name: verify
description: Run the repository's build and tests before opening or updating a pull request, and report the results.
---

# Verify

1. Run every check from the repository root. It needs only `make`, `bash` and Docker:

   ```
   make ci
   ```

   It regenerates code from the proto files, checks license headers and formatting, runs `go vet`, checks that no conformance suite imports its block's server or backends, runs the Go tests against a real PostgreSQL, builds the image, runs the conformance suite against a running store on each backend, and checks the Python client. `AGENTS.md` lists the single targets.
2. If `make ci` changed generated files, include them in the change. If `make verify` reports that `go.mod` is not tidy, fix it and run again.
3. If the change affects the manifests or runtime behavior, install it on a cluster and run the conformance command as described in `docs/trajectory-store.md`.
4. Report each command with its result, and the summary line of each conformance run: the profile and how many requirements passed, failed and were not checked. Say plainly which checks failed and which could not run. Do not describe a change as verified unless the check was actually run.
