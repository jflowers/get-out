---
tag: mcpserver-allowlist
author: jay-flowers
category: pattern
created_at: 2026-12-06T12:23:21Z
identity: mcpserver-allowlist-20261206T122321-jay-flowers
tier: draft
as_of: "get-out@b1c14e5bde05a560fc0b083b35e96696a1b65efb"
---

Per-agent allowlists: the profile-map file must carry the five-step precedence (--allowlist flag, --profile, legacy flat, empty fail-closed, plus new-shape-without-profile warned-closed) plus explicit __legacy__ reservation so allowlist gating and startup precedence fail deterministically.
