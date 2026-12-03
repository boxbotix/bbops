## ADDED Requirements

### Requirement: Review host selection and result delivery

The harness SHALL select the herdr app launcher for `herdr` and the legacy terminal launcher for `herdr-cli`. Each supported host manifest SHALL use the host-bound notification command to return the review result to the requesting session.

#### Scenario: A reviewer starts on a herdr host
- **WHEN** the requester selects the herdr app or legacy CLI
- **THEN** the selected manifest starts the review using the corresponding client and identifies the reviewer and the return destination for notification

#### Scenario: A reviewer completes on a supported host
- **WHEN** the reviewer on herdr, herdr-cli, Enjoy or T3 Code submits its review record
- **THEN** its launch instructions route the completion notification through that host to the original requester
