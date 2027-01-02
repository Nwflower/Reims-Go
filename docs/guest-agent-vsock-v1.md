# Guest Agent STREAM RPC v1

The host may probe a VM-bound stream only after its runtime advertises a native agent endpoint. Until a guest binary ships, leave the transport unset. Existing scripts, JXA, DNS proxy, HTTP and WebDAV remain active. An explicit loopback bridge is for local integration tests. A production bridge must authenticate the VM before exposing a stream. No port is reserved or scanned.

## Transport

The VMM provides a connected VirtIO-vsock STREAM (host CID 2, guest CID ≥ 3, u64 CID and nonzero u32 service port). The backend owns the 44-byte little-endian packet header, REQUEST, RESPONSE, RST, SHUTDOWN, RW, CREDIT_UPDATE and CREDIT_REQUEST (1–7), buffering and credit. Only RW carries bytes, up to 65,536 per packet. RPC frames can span packets. Device reset and restore invalidate the connection. Reconnect and negotiate again, with no request replay.

## Frames and negotiation

Each frame is a four-byte little-endian unsigned length followed by that many UTF-8 JSON bytes (1 through 1,048,576). The client serializes calls. IDs start at 1 and increase per stream. A reply echoes the version and ID and includes exactly one of `result` (possibly null) or a nonempty `error` string.

```json
{"v":1,"id":1,"method":"hello","params":{"capabilities":["clipboard","shared-dir.mount","drag-drop","display.resize","drivers.metadata"]}}
{"v":1,"id":1,"result":{"capabilities":["display.resize"]}}
{"v":1,"id":2,"method":"display.resize","params":{"width":1920,"height":1080}}
{"v":1,"id":2,"result":true}
```

Only mutually supported method names are enabled. Clipboard carries a direction and text. Mount requests identify an already authorized virtio-fs tag and read-only flag. Drops reference an opaque transfer ID. Resize uses positive pixel dimensions. Driver metadata returns driver names and versions. Host policy and per-VM grants still apply. Bulk file data stays on the share.

A missing transport, failed hello (3 s), unsupported version or empty intersection selects the existing bridge. Missing methods fall back individually before dispatch. A framing error, mismatched reply, interrupted call or timeout (30 s maximum) closes the session. Surface the failed call to the caller because a mutation may already have run. Guest binary, hardware and reset integration remain 待验证.
