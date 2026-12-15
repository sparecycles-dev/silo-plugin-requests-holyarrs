# Contributing to the HolyArrs Requests Plugin

The [Silo contribution guide](https://github.com/Silo-Server/.github/blob/main/CONTRIBUTING.md)
covers project-wide coordination, focused changes, evidence, AI disclosure, and
pull request expectations. Those requirements apply here; this guide adds the
plugin-specific workflow.

## Develop

```sh
go vet ./...
go test ./...
gofmt -l .        # prints nothing when formatted
make build        # local binary
make build-linux  # linux/amd64 binary to upload to a Silo server by hand
```

Tests run against a fake HolyArrs API (`router_test.go`), so they need no
HolyArrs or Silo server.

## Release

Maintainers cut releases. Pushing a `v<semver>` tag runs
[`release.yml`](.github/workflows/release.yml), which calls the shared
`Silo-Server/.github` plugin release workflow. It builds the binaries for every
platform in `manifest.json`, signs them with GitHub artifact attestations,
publishes the GitHub release, and asks the
[approved community catalog](https://github.com/Silo-Community/silo-plugins) to
pick it up when the `SILO_PLUGINS_DISPATCH_TOKEN` secret is set.

1. Commit a change that only raises `version` in `manifest.json`, on `main`.
2. Tag that commit `v<version>` and push the tag.

The workflow publishes nothing if the tag is not `v<semver>`, `manifest.json`
`version` does not match the tag, or the tagged commit is not the commit on
`main` that raised `version`. Do not move or delete a pushed tag; release the
next version instead.
