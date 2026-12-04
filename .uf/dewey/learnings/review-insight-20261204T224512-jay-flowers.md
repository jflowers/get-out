---
tag: review-insight
author: jay-flowers
category: pattern
created_at: 2026-12-04T22:45:12Z
identity: review-insight-20261204T224512-jay-flowers
tier: draft
as_of: "get-out@ab8cf437fb70a8d2a60b39bfe8c62609f4e4a53b"
evidence:
  - "session:uf.unleash/opsx-config-cleanup-v2"
  - "dewey:internal/cli/selfservice.go"
  - "dewey:.uf/artifacts/dispatch/2b19fee7-09cd-4a4f-8782-9d06af114175.json"
---

Review-council fix loop on opsx/config-cleanup-v2 (get-out #20): the council's one HIGH finding — an orchestration function (runDoctor) with Q4 complexity and zero direct tests — was closed not by testing through the process-global os.Stdout (the existing captureStdout helper swapped os.Stdout, a -race cross-test hazard that also forced every using test to stay sequential) but by refactoring: extract the orchestration body (runDoctorChecks(w io.Writer, home, goos string)) behind a thin os.Exit wrapper, introduce a doctor struct owning its writer and pass/warn/fail counters (replacing three pointer-out params), convert every check function to a *doctor method, and delete captureStdout entirely. A table-driven TestRunDoctor with exact pass/warn/fail counts per scenario (temp configDir chmod 0700 to match runInit's steady state, closed Chrome port 1, temp home for hermetic legacy checks) moved the function from CRAP 24.6 at 59% coverage to 14.98 at 77.3% and took the dispatch from 11 findings (REQUEST CHANGES) to 3 LOW advisories (APPROVE WITH ADVISORIES) in one iteration. Key detail: t.TempDir() is 0755 in this environment, not 0700 — normalize config-dir fixtures with an explicit chmod or the permissions warning breaks exact count assertions.
