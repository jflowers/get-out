## 1. Guardrails

- [ ] 1.1 Replace the `## Guardrails` section of
  `.opencode/commands/speckit.implement.md` with the block from `/uf.init`
  Step 6

## 2. Verification

- [ ] 2.1 Confirm the section matches uf's block exactly and the rest of the
  file is unchanged
- [ ] 2.2 Run CI's checks: `go build ./...`, `go vet ./...`,
  `go test -race -count=1 ./...`
- [ ] 2.3 Verify constitution alignment against `proposal.md`
