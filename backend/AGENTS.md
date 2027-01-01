# Go V2 backend contributor guide

- HumanEngine V2 runs exclusively on the Go host (`cmd/humanengine`) and WASI/WASM V2 plugin guests (`wazero`). Zero Node.js worker processes exist at runtime.
- Keep business logic in focused packages. `cmd/humanengine` composes owners; HTTP handlers publish consistent snapshots via `recovery.ReadPublisher` and execute mutations through their owning domain stores and `recovery.Authority`.
- Preserve scene/person isolation, simulation boundaries, recall/edit semantics, exact durable authority intent/ACK recovery, and automatic V1→V2 relational SQLite migrations on startup.
- Built-in plugins (`snowluma`, `typing-delay`, `web-read`, `web-search`) execute as independent V2 WASM packages loaded from `/opt/humanengine/plugins` in production containers, keeping the host executable decoupled (`make plugin-layout-check`).
- Backend SQLite builds require the `sqlite_fts5` build tag. Disk-backed writer installations keep `main.sqlite` and `authority/` in independent sibling directories validated by `recovery.AuthorityPath`.
