<!-- Delta for capability export-mode-removal, carried by
     change config-cleanup-v2: CC-FR-003's stale-key warning
     supersedes this capability's silently-ignored tolerance
     for `mode`. Requirement id EMR-FR-001 is allocated from
     the export-mode-removal range (capability-prefixed per
     OpenSpec convention); future export-mode-removal
     changes continue from EMR-FR-002. -->

## ADDED Requirements

None.

## MODIFIED Requirements

### Requirement: Conversation Configuration

ID: EMR-FR-001

The `mode` field is removed from
`ConversationConfig`. All conversations are
exported using browser credentials. Existing
config files with `"mode"` or `"localExport"`
keys on entries continue to load without error,
and `LoadConversations` MUST return a stale-key
warning naming those keys, per config-cleanup
CC-FR-003.

Previously: Existing config files with `"mode"`
fields continue to load without error (the field
is silently ignored by Go's JSON decoder).

#### Scenario: Legacy config with mode field
loads with warning
- **GIVEN** a `conversations.json` file with
  entries that have `"mode": "api"` or
  `"mode": "browser"`
- **WHEN** `LoadConversations` is called
- **THEN** the config MUST load successfully
- **AND** a stale-key warning naming `mode` MUST
  be returned (the field is no longer silently
  ignored)

## REMOVED Requirements

None.
