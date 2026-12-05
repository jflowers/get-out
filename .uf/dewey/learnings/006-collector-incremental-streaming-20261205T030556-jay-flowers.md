---
tag: 006-collector-incremental-streaming
author: jay-flowers
category: decision
created_at: 2026-12-05T03:05:56Z
identity: 006-collector-incremental-streaming-20261205T030556-jay-flowers
tier: draft
as_of: "jflowers/get-out@c23a13515b0ff9b82496c2c6f4a1ece3b78774a8"
evidence:
  - "dewey:.uf/artifacts/dispatch/61434d01-f338-4af5-9dfa-230f692415e4.json"
  - "dewey:.uf/artifacts/dispatch/f4aa6ef0-c2c2-45c5-b5ce-51d82bd2bae5.json"
  - "dewey:jflowers/get-out#23"
---

006-collector-incremental-streaming code-review fix loop (2026-12-05): review-council iteration 1 returned REQUEST CHANGES with 9 findings; all resolved in one pass (commit c23a135) by splitting them three ways — (a) the four code-hardening findings (symlink escape guards, stale-tmp recovery, doctor traversal parity, test robustness) implemented in-session with pinning tests, (b) the three divisor-curator website-gate findings satisfied by filing gh issues in unbound-force/website with the gate's labels (docs #507 per the AGENTS.md Website Documentation Gate, blog #508, tutorial #509) rather than by any code change, and (c) the one LOW finding against pre-existing 003-distribution code (setup-browser credential preview in helpers.go) deferred with documented rationale instead of changed mid-review — altering user-facing UX of an unrelated command is a human decision. Iteration 2 returned APPROVE WITH ADVISORIES (4 LOW nits). Durable pattern: curator content-pipeline findings are issue-filing work, and findings on code outside the branch diff get deferred with rationale, not silently fixed.
