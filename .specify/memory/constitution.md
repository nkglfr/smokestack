# smokestack Constitution

Public latency monitoring for network operators: one binary, exact percentiles,
public status pages and a federation between operators. This constitution codifies
the principles already stated in `docs/DESIGN.md` §1 and applies to every feature
specified, planned and implemented with Spec Kit.

## Core Principles

### I. One binary, one dependency (NON-NEGOTIABLE)
- smokestack ships as a single static Go binary (amd64, arm64). The web interface is
  embedded; the process never serves a file from disk, so databases and keys can never
  be reached through a URL.
- The only direct dependency is `modernc.org/sqlite` (pure Go, no cgo). Everything else
  uses the Go standard library, including S3 request signing and password hashing.
- A plan that adds a dependency, cgo, an external service (database server, queue,
  cache) or a build step for the web UI is rejected unless the constitution is amended first.

### II. The measurement comes first
- Probes are isolated from the web interface: web traffic, the back-office or the API
  must never delay or distort a measurement.
- Every protocol measures what it claims, on the same time axis as the others; a reply
  that is semantically a failure (bad stratum, SERVFAIL, 5xx…) is recorded as loss with
  its reason, never graphed as healthy.
- Probes never act on the measured target beyond what the measurement needs
  (no authentication attempts, no load generation).

### III. Exact statistics
- Percentiles are never averaged. They are recomputed from merged histograms at every
  zoom level, from one year down to 30 seconds.
- Retention, rollups and S3 archives must preserve that property; any change to storage
  formats ships with a migration and tests proving the figures are unchanged.

### IV. Light and fast to deploy
- Native install on any Linux server with systemd in under a minute, via `install.sh`,
  on a small VM as well as on a dedicated server. The native install is the reference;
  the container image exists for tests only and must keep its documented limitations.
- Signed releases and in-place updates with automatic rollback must keep working.

### V. Security by default
- The back-office is private; the API uses scoped API keys, not the admin token.
- Federation and probe links are authenticated; inputs from peers are untrusted.
- Security fixes follow `SECURITY.md`.

### VI. International and documented
- Public pages are multilingual (currently 10 languages); the back-office is in English.
- Every user-visible string goes through `i18n`; a feature is not done until its strings
  exist in every shipped language.
- Design notes exist in English and French (`docs/DESIGN.md`, `docs/DESIGN.fr.md`);
  user-facing changes update `README.md`, `DEPLOY.md` and `CHANGELOG.md`.

### VII. Neutral, public project
- Released under Apache 2.0. Code, docs, examples, screenshots and history contain no
  reference to a specific operator, company or city: examples use `example.net`,
  documentation prefixes and fictional data.

## Quality gates

- `go vet`, `staticcheck` (see `staticcheck.conf`) and `go test ./...` pass before merge;
  CI (`.github/workflows/ci.yml`) is green.
- New behaviour comes with tests in the matching `*_test.go` file; bug fixes come with a
  regression test.
- `CHANGELOG.md` entries are written as release notes: the release workflow publishes
  them verbatim (see `DEPLOY.md` §6).

## Development workflow

- Features follow Spec Kit: `/speckit-specify` → (`/speckit-clarify`) → `/speckit-plan`
  → `/speckit-tasks` → (`/speckit-analyze`) → `/speckit-implement`. Specs live in
  `specs/NNN-feature/`.
- Proposals not yet accepted stay in `docs/design/`; once accepted they become a spec.
- Each feature is developed on its own branch and merged through a pull request.
- Model mix to save tokens: see `CLAUDE.md`.

## Governance

This constitution supersedes other practices. Every plan includes a Constitution Check
against principles I–VII; any violation is either removed or justified in the plan's
Complexity Tracking and approved by the maintainer. Amendments go through a pull request
that updates this file, its version and dependent templates.

**Version**: 1.0.0 | **Ratified**: 2026-11-30 | **Last Amended**: 2026-11-30
