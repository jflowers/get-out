---
tag: openspec
author: jay-flowers
category: gotcha
created_at: 2026-12-10T18:56:17Z
identity: openspec-20261210T185617-jay-flowers
tier: draft
as_of: "get-out@e67d46dda2b28e65b3511a648dcbf756d112b221"
---

OpenSpec change directories in get-out: meta-prompt pack MP-012 requires design.md (context, numbered decisions, risks), and 17 of 19 directories under openspec/changes/ carry it — but the two most recent (collect-refuses-without-ingest-endpoint, guardian-native-classification) landed without one, so practice has drifted lighter. PR #197's enterprise-grid-all-cookies change likewise omitted design.md while carrying decisions not recorded in artifact form (all cookies vs the minimal d+d-s set issue #196 proposed testing; URL-decoding CDP cookie values). Calibration for the Curator: flag the omission at LOW when the decisions are otherwise captured in proposal/spec prose; reserve MEDIUM+ for decisions recorded nowhere in the change directory.
