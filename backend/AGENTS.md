# Go migration contributor guide

This branch implements the user-requested Go backend migration; it supersedes the repository's older TypeScript-runtime preference for this directory.

- Keep business logic in focused packages. The command composes services; HTTP handlers do not own bot state or call a global bot queue for queries.
- Preserve the baseline API and robot behavior. Add differential fixtures before replacing a domain. Do not proxy unfinished bot operations back to the TypeScript server and call them migrated.
- Keep scene/person isolation, simulation boundaries, recall/edit semantics, exact durable authority intent/ACK recovery, and no restart replay.
- Do not introduce protective resource caps or silent truncation. Distinguish existing product policy and intrinsic protocol widths from new admission limits.
- V1 uses a lazy shared Node process with unloadable worker isolates. Zero enabled V1 plugins means no Node process. Disabling the last V1 plugin exits that process.
- V2 builtin business logic executes in distributed WASM modules. A manifest or native callback wrapper alone is not a completed migration.
- Plugins own their manifests, configuration semantics, protocol and lifecycle. Keep plugin-specific IDs and behavior out of shared host services; preinstalled packages may be selected only at the distribution composition boundary. The host supplies versioned capabilities, plugin-scoped credentials and lifecycle admission, not database handles. Independence is verified by booting the same host without any plugin and installing, replacing and removing a separate plugin artifact without rebuilding the host.
- Ship all built-in plugins as independent WASM packages in the production Docker image. Load them from an image-owned directory separate from operator mounts, and keep the host executable independent. A normal image update must not require a separate installation or local plugin entry for built-ins.
- Keep generated build outputs out of Git: do not commit plugin dist directories, compiled guests, or generated checksum and artifact metadata for those outputs. Build WASM from source with the Go version in go.mod and run the bundled guest verification before pushing. Keep dependency lockfiles and checksums that pin external inputs.
- Run gofmt, Go race tests/vet, actual WASM execution, source-free bundle tests, Node/Go differential tests and affected frontend checks. Keep generated REST types generated from source schemas.
- Use only synthetic fixtures. Never commit live databases, keys, chat content or credentials. If a publication step is blocked, leave it blocked rather than bypassing it.
- Commit and push verified HumanEngine changes directly to `master` with a normal fast-forward update. An implementation checkpoint is not a declaration of full parity or production readiness.

- Backend SQLite builds require the `sqlite_fts5` profile. Use Makefile targets or explicitly pass that tag; bundle and native ICU builds combine it with their own tags. An untagged backend must reject database startup clearly rather than silently omit projections. WASI plugin builds remain separate.
- Disk-backed writer fixtures must put the main database and authority in independent sibling directories (for example `root/live/main.sqlite` and `root/authority`) and validate `recovery.AuthorityPath` during setup. A read-only fixture layout is not sufficient evidence that real writer operations can run; never relax the production independence check to make a test pass.

- Keep the default Go command build independent of SnowLuma: neither its import graph nor a replacement module may resolve inside `plugins/snowluma`. The `bundled_wasm` compatibility distribution is the only static SnowLuma composition until external package parity is verified. Run `make unbundled-plugin-graph-check` when editing this boundary.
