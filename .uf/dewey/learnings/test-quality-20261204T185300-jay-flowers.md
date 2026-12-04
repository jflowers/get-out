---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-04T18:53:00Z
identity: test-quality-20261204T185300-jay-flowers
tier: draft
as_of: "get-out@fb6f194315ca2d7a9b827c3553c78f12a0c82c51"
---

Byte-budget truncation tests that pair even budgets with 1- and 2-byte runes never place the cut inside a rune, so the mid-rune back-off branch (cut while !utf8.RuneStart(s[cut])) is never executed — the tests pass with the branch deleted or inverted. In get-out PR #52, all four truncation fixtures (ASCII cut at 10 and 64; two-byte 'é' sequences cut at 10 and 64) landed on rune starts by arithmetic coincidence. To actually exercise UTF-8 boundary handling, fixtures must use 3-byte runes (strings.Repeat(\"中\", 4) with budget 10 needs back-off to 9) or odd budgets against 2-byte runes (budget 11 against 'é'×20 needs back-off to 10). Rule of thumb: for a `limit`-bytes truncation helper, at least one test case must have (limit mod runeWidth) != 0 for a runeWidth > 1.
