# Official v0.19.2 dependency measurement

This read-only profile measures the existing fork repairer against a separate
official snapshot. The v0.11.0 series is tied to its original base. Its first
patch fails to apply to v0.19.2. This profile performs no historical replay,
native app removal, release publication or manual dependency edits.

The first commit adds the fork's seven-day, no-downgrade and exotic-subdependency
settings to the official tag without changing the lockfile. There are no new
trust exclusions. Both scans start from this prepared tree. The candidate
adds only the changes selected automatically by the same catalog selector,
registry checks, pnpm policy probe and peer-aware lockfile projection used for
v0.11.0. The measurement considers every affected catalog entry in sorted
order and batches up to eight eligible replacements. Unsupported ranges,
mixed installed versions, packages outside the catalog and changes requiring
a broader graph refresh are recorded for review. The selected batch must
regenerate, install frozen and clear the selected advisories without new npm
IDs. Any failure blocks the measurement.

In a fresh Linux scratch directory, provide bin/govulncheck and the clients
pinned in the measurement workflow. Run Python with an absolute path to
measure.py and the -I flag. The output under evidence/ contains distinct ID
sets and deltas by scanner, review reasons, both full-lock gate results and
the lockfile patch and incremental bundle when a change was made. OSV and
Trivy include both Go and npm dependencies. Govulncheck runs on server/ with
its pinned Go version. The scanners use live advisory databases. Their IDs
can refer to the same vulnerability, so do not sum their counts.

A complete measurement still exits nonzero for any residual advisory, failed
policy, failed frozen install or missing coverage. Check the phase and gate
results before interpreting a zero delta. The bundle requires the official
base commit. This profile is dependency-only and gives no release approval.
