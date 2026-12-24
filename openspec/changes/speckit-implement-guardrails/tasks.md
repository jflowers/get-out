## 1. Guardrails

- [x] 1.1 Replace the `## Guardrails` section of
  `.opencode/commands/speckit.implement.md` with the block from `/uf.init`
  Step 6
- [ ] 1.2 Do the same for `speckit.constitution.md` and
  `speckit.taskstoissues.md`, each with its own block

## 2. Verification

- [ ] 2.1 Confirm each section matches uf's block exactly and the rest of
  each file is unchanged
- [ ] 2.2 Run CI's checks: `go build ./...`, `go vet ./...`,
  `go test -race -count=1 ./...`
- [ ] 2.3 Verify constitution alignment against `proposal.md`
