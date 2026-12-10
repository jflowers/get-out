---
tag: security
author: jay-flowers
category: pattern
created_at: 2026-12-10T19:18:38Z
identity: security-20261210T191838-jay-flowers
tier: draft
as_of: "get-out@1a82089125af4d4ff090ff4038ac4be47bc394a1"
---

Enterprise Grid fix expanded browser cookie extraction from single d-cookie to full slack.com header via CDP — security-sensitive extraction benefits from a pure helper (filter + QueryUnescape + join + fail-closed d-cookie check) with suffix-based domain matching rather than substring Contains, enabling table-driven regression for the auth-critical path without expanding secret logging.
