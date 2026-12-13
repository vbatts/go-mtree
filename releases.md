# How to do releases:

* Create a changeset with an update to `version.go`
 - this commit will be tagged
 - add another commit putting it back with '-dev' appended
* gpg sign the commit with an incremented version, like 'vX.Y.Z'
* Push the tag
* Create a "release" from the tag on github
 - include the binaries from `make build.arches`
 - write about notable changes, and their contributors
 - PRs merged for the release

## The `oci` module

`./oci` is a separate Go module, so it is released with its own tag, after the one for the main module:

* In `./oci`, `go get github.com/vbatts/go-mtree@vX.Y.Z` (once it depends on it), and commit
 - development uses the parent directory through `oci/go.work`, so without this the released module may not build
 - check this with `GOWORK=off go build ./...`
* Tag that commit as `oci/vX.Y.Z`, and push the tag
