# Merge checks and repo layout

## What

1. CI that blocks a merge when code, browser behaviour or the Docker stack breaks.
2. Packages grouped by role instead of one flat list.

## Why

Future changes should be safe to merge without checking everything by hand. Today:

- `main` is unprotected and CI runs only `go vet` and `go test`.
- Chrome and Postgres tests skip when they cannot start, and CI still passes.
- The Docker images are never built in CI.
- CI misses a reachable vulnerability in Go 1.27.4 (GO-2026-7052, fixed in 1.27.5), 3 unformatted files and unused code.
- The root folder holds 16 Go files and `engine.go` has 1000 lines.

## Approaches

| Layout | Trade-off |
| --- | --- |
| **Group by role (chosen)** | Clear place for new code. Import paths change, which is cheap now: no releases, stars or forks. |
| Tidy the root only | Nothing breaks for importers, but the flat package list stays. |
| Move the core into `pkg/` | Longer main import path for no gain. Rejected. |

## How

Three pull requests, in this order.

### 1. Merge checks

CI jobs, run in parallel on every pull request and on pushes to `main`:

| Job | Runs | Required |
| --- | --- | --- |
| `lint` | `gofmt -l`, `go mod tidy -diff`, `go vet`, staticcheck, actionlint | Yes |
| `test` | `go test -race` on all packages; any skipped test fails the job | Yes |
| `docker` | `make smoke` | Yes |
| `vuln` | govulncheck; also weekly | No: a new advisory must not block unrelated work |

- `make lint` and `make smoke` run the same commands locally. Linter versions are pinned.
- `make smoke` builds the images, starts the compose stack, waits up to 3 minutes for the demo `login-logout` journey to pass in Chrome, prints logs on failure and always removes its stack. It uses its own compose project name and a free local port, so it can run next to `make up` or `make run-demo` and never touches their data.
- `TestNoBrowserGraceful` skips when Chrome is installed. It will hide Chrome by clearing `PATH`, so a full run has no skips.
- Dependabot opens weekly grouped updates for Go modules, GitHub Actions and Docker images.
- Fixes needed to pass: Go 1.27.5, `golang.org/x/net` 0.64.0, formatting, unused code, current action versions.

GitHub settings, applied after the jobs have passed once:

- Changes to `main` need a pull request that is up to date and has `lint`, `test` and `docker` passing. No approval is required, since there is one maintainer. The rule applies to the owner too.
- No force-pushes to `main` and no deleting it.
- Branches are deleted after merging.

### 2. Chrome journeys fix (pull request 11)

Update it from `main` so it runs the new checks, then merge.

### 3. Layout

Moves and renames only, with no behaviour change.

```
*.go               core library; engine.go split:
                     engine.go    Config, Engine, setup, targets
                     contracts.go Checker, Runner, Fetcher and related types
                     schedule.go  scheduling, workers, sharding
                     visit.go     running a visit, storing findings
                     fetch.go     HTTP fetching and form submission
runners/           explorer, journey, browserjourney, autoflow
checks/            http, assets, content (was checkers)
checks/jserror/    JavaScript errors in Chrome
store/postgres/    was storepg
internal/dashboard was httpui
internal/alerts
internal/brokensite was examples/brokensite
test/e2e/          full-stack tests from e2e_test.go
cmd/ configs/ deploy/   unchanged
```

- The memory store stays in the core, because the core's own tests use it.
- Tests that use unexported code stay beside that code.
- Files move with `git mv`, so history follows them. README, config comments and the Makefile are updated to the new paths.
- Packages under `internal/` can no longer be imported by other projects.
- Done when the same tests pass as before the move, `make smoke` passes, and `go install .../cmd/synthusersd` still works.

## Not included

Coverage targets, release automation, CodeQL, and any change to the dashboard, config format or JSON API.
