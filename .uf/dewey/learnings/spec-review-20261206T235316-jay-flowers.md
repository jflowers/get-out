---
tag: spec-review
author: jay-flowers
category: pattern
created_at: 2026-12-06T23:53:16Z
identity: spec-review-20261206T235316-jay-flowers
tier: draft
as_of: "jflowers/get-out@ba0456169522db377753a0efdc094187dcf9fdb8"
---

Spec review loop for the update-readme-agents-md-and-constitution OpenSpec change (branch opsx/update-readme-agents-md-and-constitution, 2026-12-06) converged over three iterations from 10 findings to a clean APPROVE WITH ADVISORIES. The practice that drove convergence: before writing any spec fix, verify the claim against the landed code first (pkg/ingest/guard.go's classifier proof fields — non-empty classifier identifier, RFC 3339 classification timestamp, empty sensitivity categories; NewServer's archive-root startup canonicalization; pkg/rawrecord DayBucket's ts-derived day components), then cite that landed behavior in the spec text. Vague spec phrases like "lacking classifier proof" were the HIGH-severity findings; naming the exact landed contract eliminated them. The two remaining LOW advisories (missing per-requirement FR id lines in the three spec files; design.md Decision 5's "IV-VI" numbering shorthand) were recorded for the final report and deliberately not applied after approval, preserving the council-reviews-final-artifacts invariant.
