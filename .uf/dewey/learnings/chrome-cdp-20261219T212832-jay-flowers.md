---
tag: chrome-cdp
author: jay-flowers
category: gotcha
created_at: 2026-12-19T21:28:32Z
identity: chrome-cdp-20261219T212832-jay-flowers
tier: draft
as_of: "get-out@0126c6139cb75b4e6e9051b9696733eae3479233"
---

chromedp v0.14.2's remote-allocator path (NewRemoteAllocator + NewContext, optionally WithTargetID) sends Target.closeTarget whenever the allocator or target context is canceled — closing the user's real browser tabs, and NewContext with no target ID also leaks an about:blank tab per call. To attach to an existing page tab safely: GET /json/version to verify CDP reachability, GET /json/list to find the target's webSocketDebuggerUrl, dial it directly with chromedp.DialContext, and write raw cdproto.Message frames (Runtime.evaluate with awaitPromise+returnByValue); on shutdown close only the client Conn so the user's tab survives even on SIGINT. Note chromedp.Conn.Read ignores ctx: watch ctx.Done() in a goroutine and close the socket to unblock a stuck read, marking the executor closed so subsequent Evals fail fast.
