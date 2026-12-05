---
tag: state-store
author: jay-flowers
category: pattern
created_at: 2026-12-05T15:16:52Z
identity: state-store-20261205T151652-jay-flowers
tier: draft
as_of: "get-out@bdf9d82acc64efc2c125476f086a237a76d4571e"
---

In get-out 007-v2-cli-roles (branch 007-v2-cli-roles, 2026-12-05), the status command's collector block initially followed consented spec wording ("stateDir when set, else configDir") that would have pointed status at a collector-state.json root collect never writes — collect resolves its checkpoint through collector.NewFileStateStore(configDir) (pkg/collector/collector.go:727) and applyDefaults always fills stateDir, so a stateDir-derived path silently diverges from the writer's actual root and operators see a false "no state yet". Reading the ground-truth code before finalizing the clause corrected it to one rule: status reads through the SAME store collect writes (NewFileStateStore(configDir)); stateDir stays validated and persisted but does not relocate the checkpoint. Review insight: when a spec clause names a path another component owns, read that component's resolution code before consenting to the wording — config-derived alternate roots break the single-writer identity, and the breakage is silent (empty state, not an error).
