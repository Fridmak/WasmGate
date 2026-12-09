# Go plugins

Reserved for a Go author SDK. Nothing is implemented yet: the directory exists
so the plugin tree is grouped by language from the start.

Until a Go SDK lands, write ABI v4 guests on the Rust SDK in
[`../rust/sdk/`](../rust/sdk/) or on the raw `wg-common` bindings in
[`../rust/examples/common/`](../rust/examples/common/). The host only loads the
compiled `.wasm`, so a future Go SDK needs no host change.
