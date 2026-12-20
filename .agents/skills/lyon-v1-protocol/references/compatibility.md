# `/v1` Compatibility & Versioning Policy

| Change Type | Allowed in `/v1`? | Required Guard |
| :--- | :---: | :--- |
| Add new optional response field | Yes | Clients ignore unknown fields |
| Add new SSE event `kind` | Yes | Clients skip unknown kinds without advancing corrupted state |
| Add new optional request field | Yes | Gate client transmission behind `GET /v1/capabilities` |
| Add new REST route | Yes | Register in `contracts/v1/openapi.yaml` and advertise via `/v1/capabilities` |
| Rename/remove field, change enum semantics, or make optional input required | **No** | Introduce parallel `/v2` route with documented deprecation window |

## `handsv1` Tunnel Compatibility (`runtime/api/proto/handsv1/`)

- `tunnel.proto` and `handsv1.go` MUST share identical field numbers and JSON tags (`action_sha=20`, `FsRequest.Op.DELETE=6`, `refuse_unread=10`, `stdin_data=11`).
- Never reuse or renumber existing protobuf field numbers.
