## MODIFIED Requirements

### Requirement: Clean-room common.xml MAVLink v2 frame codec and zero-GPLv3 dependency guard
`internal/mavcodec` SHALL encode and decode MAVLink v2 (`0xFD`) frames restricted strictly to MIT `minimal.xml` and `common.xml` for the 17-message `0xB1` contract (`#0`, `#1`, `#31`, `#32`, `#33`, `#42..#47`, `#51`, `#73`, `#76`, `#77`, `#84`, `#253`) and mission constants, enforcing `1..=maxPayloadLen` and returning typed errors without panicking on bad frames, CRCs, or excluded IDs (`#37..#41`), while tests forbid GPLv3/`ardupilotmega` and `semlink`/`semops` imports.

#### Scenario: All nine contract messages round-trip through MAVLink v2 0xFD wire bytes
- **WHEN** representative frames for `#0`, `#1`, `#31`, `#32`, `#33`, `#76`, `#77`, `#84`, and `#253` (`sysid` `1..=254`, `compid = 1`) are encoded to bytes and decoded back
- **THEN** every frame starts with MAVLink v2 magic `0xFD`, preserves `sysid`, `compid`, sequence number, and all contract payload fields, and round-trips losslessly

#### Scenario: Eight 0xB1 integer mission messages match MIT common.xml X.25 wire oracles and v2 zero-trimming across unsigned and signed frames
- **WHEN** `#42` (`CRC_EXTRA = 28`, `18 B`, `total = 65535`), `#43` (`132`, `2..3 B`), `#44` (`221`, `9 B`), `#45` (`232`, `3 B`), `#46` (`11`, `2 B`), `#47` (`153`, `8 B`), `#51` (`196`, `5 B`), and `#73` (`38`, `38 B`, `NaN` `param4`) round-trip unsigned and signed
- **THEN** all 8 integer mission messages match independent little-endian + X.25 CRC wire-byte oracles in both value and pointer forms
- **AND** encoders strip trailing `0x00` bytes down to a minimum of `1` byte while decoders zero-extend shorter valid payloads in `1..=Full v2 Len`

#### Scenario: Corrupted CRC, non-v2 magic, truncated bytes, or unsupported message IDs fail cleanly
- **WHEN** `DecodeFrame` and `DecodeVerifiedFrame` receive truncated slices, `0`-byte or `> Full v2 Len` payloads, MAVLink v1 `0xFE` frames, bad X.25 CRCs, or IDs outside `{0, 1, 31, 32, 33, 42..47, 51, 73, 76, 77, 84, 253}` (including `#37`, `#38`, `#39`, `#40`, `#41`)
- **THEN** they return a non-nil typed `*DecodeError` (`ErrInvalidFrame` on `0`-byte or `> Full v2 Len` payloads; `ErrUnsupportedMessage` with matching `MessageID` on `#37..#41` and non-contract IDs) and never panic

#### Scenario: Dependency graph and module manifest exclude ardupilotmega and GPLv3 dialects
- **WHEN** the repository dependency guard inspects `go.mod`, `go.sum`, and `go list -deps ./...`
- **THEN** zero packages or modules match `ardupilotmega`, `ardupilot`, `betaflight`, `inav`, `cleanflight`, `semlink`, or `semops`
