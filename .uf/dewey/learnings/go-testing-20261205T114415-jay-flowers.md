---
tag: go-testing
author: jay-flowers
category: pattern
created_at: 2026-12-05T11:44:15Z
identity: go-testing-20261205T114415-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
evidence:
  - "dewey:.uf/artifacts/dispatch/d01d05fc-8378-4b10-be59-85cc55f625c9.json"
---

Exit-code matrices tested at the core-function level (e.g. collectRun) leave the cobra delivery layer unguarded: flag registration in init() (a typo'd flag name or wrong-variable binding breaks the documented CLI with the suite green) and cobra flag-parse errors, which return non-ExitError values from Execute() and therefore fall through to the generic exit code at the os.Exit(ExitCode(err)) boundary — so a documented 'bad flags → exit 2' contract can silently diverge to exit 1 with no failing test. Extends learning/go-testing-20261204T125535-jay-flowers (PR #39): the command-layer vectors needed are (a) Execute() with an unknown flag asserting the documented bad-args code, and (b) a Flags().Lookup pin that the documented flags bind to the variables the core function reads.
