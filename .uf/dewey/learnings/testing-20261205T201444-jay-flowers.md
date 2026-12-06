---
tag: testing
author: jay-flowers
category: gotcha
created_at: 2026-12-05T20:14:44Z
identity: testing-20261205T201444-jay-flowers
tier: draft
as_of: "get-out@680ab7e0e625f11b8126f55bb9097969ec513866"
---

get-out repo: traversal-escape tests that use ../../.. relative paths must pin the resolution target inside the per-test temp area — on Linux CI runners t.TempDir() is only /tmp/<test>/001 deep, so ../../../etc escapes to the real /etc and not-created assertions can never hold (macOS temp dirs are deep enough to mask this). Pattern (commit 71cc0eb): create tmp := t.TempDir(), nest a cwd three levels inside it (tmp/nest/three/levels), t.Chdir(cwd), then ../../../ resolves back inside tmp on every platform. Also: on macOS t.TempDir() lives under /var/folders which is itself a symlink to /private/var — tests asserting resolved absolute paths must compare against filepath.EvalSymlinks of the temp dir, never the raw t.TempDir() string.
