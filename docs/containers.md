# Docker Compose and GHCR

The container workflow builds the writable Go host for Linux **amd64** on Debian
Trixie. It tests the exact image with Compose before any publication. The Go
host serves the Nuxt UI and API; Node 24.22.1 is available for legacy V1 workers,
not as the application server. ARM64 is not yet a verified image target.

The existing `latest` tag remains the TypeScript image during the opt-in Go
rollout. Select a verified Go image by its full `sha-<commit>` tag or immutable
digest when published. Check that the Container workflow actually published
it; a passing build alone does not publish an image. The TypeScript source is
retained on [`legacy`](https://github.com/killerprojecte/HumanEngine/tree/legacy).

## Start

Install Docker Engine with Docker Compose **2.24 or later**. Obtain `compose.yaml` and `.env.example` from the same tested repository revision, or clone the repository:

```sh
cp .env.example .env
# Edit .env locally: set a long random HUMANENGINE_ADMIN_TOKEN. Enter provider keys in the UI.
# Optional: set HUMANENGINE_IMAGE=ghcr.io/killerprojecte/humanengine:sha-<full-commit>
docker compose pull
docker compose up -d --no-build
docker compose ps
```

Open `http://127.0.0.1:3000` and enter the administration token. The published port is bound to host loopback; the process listens on `0.0.0.0` only **inside** its container. `HUMANENGINE_PORT` changes the host port. No remote access, public hosting, TLS termination, or deployment is provisioned by the workflow.

A new GHCR package is private by default; this project does not change its visibility. If pulling requires authentication, an authorized user can run `docker login ghcr.io` using their own existing credential with `read:packages` and repository/package access, according to their account policy. Do not paste credentials into chat, shell history, image build arguments, or this repository. No persistent token is created by the workflow; publishing uses its short-lived `GITHUB_TOKEN`. A permission error requires the owner to confirm package/repository access, not to make the package public.

## Configuration and storage

- `.env` stays on the host, excluded from build context and Git. Compose injects it at runtime, including custom provider credential-variable names. Set `HUMANENGINE_ENV_FILE` for a different runtime env-file path; Compose interpolation still uses the shell or its `--env-file` option. Protect env files with owner-only permissions. Docker administrators can inspect container environments; use a trusted host and never share `docker compose config` output containing secrets.
- The named `humanengine-data` volume holds `/app/data`: SQLite configuration/memory/provenance, original media, and bounded technical logs. UI-entered credentials are encrypted in SQLite; the separate `.secrets.key` installation key is persisted in the same private data volume, not inside SQLite or images. See [credential storage and backup recovery](secrets.md). The application does not restore raw conversation caches, outgoing queues, or temporary simulations after restart.
- The separate `humanengine-authority` volume holds `/app/authority`, selected by `HUMANENGINE_RECOVERY_AUTHORITY_DIRECTORY`. Retain **both** volumes across upgrades, using the same Compose project and absolute mount paths. Authority records are private recovery metadata, not a replaceable cache. An old database copy cannot prove that later deletions never happened, and a matching old authority copy does not prove freshness. See [recovery authority custody](recovery-authority.md#container-deployment-custody).
- The image runs as the unprivileged `node` user, with a read-only root filesystem, writable data and independent authority volumes and temporary directory, dropped capabilities and no privilege escalation. Named volumes receive the image directory's ownership. Existing bind mounts must be writable by UID/GID 1000; do not solve a permission error by running the application as root.
- The authenticated health check queries `/api/status` without printing its token. Unauthenticated API access remains rejected; no separate unauthenticated management endpoint is added. Compose sends SIGTERM and gives the engine 30 seconds to drain shutdown.
- SnowLuma configuration and encrypted tokens stay in SQLite; enter tokens directly in its plugin settings. Legacy environment references are optional. A WebSocket URL using `127.0.0.1` refers to the **container**, not the Docker host: configure a reachable private endpoint appropriate to your platform. No host network mode or automatic platform connection is enabled.
- Trusted local `.mjs` plugins are intentionally excluded from images. To use them, create a host plugin directory, enable the documented read-only `/app/plugins` mount in Compose, and list filenames in `HUMANENGINE_PLUGINS`. Untrusted plugins remain unsupported. Static custom-page assets must be included in a reviewed custom build's `public` directory.

## Move an existing installation to Go

Before switching an installation that uses SnowLuma, mount its independent
package read-only at `/app/plugins` and include its manifest in the
comma-separated `HUMANENGINE_PLUGINS` (for example, `snowluma-http.v2.json`).
Retain any existing entries. The Go image does not embed SnowLuma or the
other platform/utility packages. For a local build from this source, build the
package separately with `make -C backend wasm-snowluma-http-preview
SNOW_HTTP_PACKAGE_DIR=/absolute/path/to/plugins`; it produces a manifest
and WASM file. See [the plugin packaging guide](../backend/docs/plugin-management.md)
for the other independent packages. Do not delete or re-enter existing saved
tokens merely to switch runtimes.

For a normal enrolled installation, keep the same Compose service, data and
authority mounts, and `/app/data/humanengine.sqlite`. Set only the chosen Go
image reference after the plugin setup and run `docker compose pull` followed
by `docker compose up -d --no-build`. Test on a disposable matching copy
first. For rollback, stop Go and restore the existing pinned TypeScript image
reference; retain the data and authority created by the upgrade. Do not run
Go and TypeScript against the same writable installation concurrently.

## Update, stop, and local build

Back up configuration, the installation key and media before upgrading, while retaining independent current authority custody separately. See [operations](operations.md) for consistent SQLite backup/fresh restore; do not copy a live SQLite main file alone and omit its WAL. `docker compose stop` stops without removing data. `docker compose down` retains named volumes; **`docker compose down --volumes` destroys them** and is not an update step.

An existing pre-gate database can report `recovery_legacy_enrollment_required` on
upgrade. This is a database safety gate, not an image-pull failure. Do not delete
the database or authority to make startup succeed. Follow the
[one-time stopped-service enrollment procedure](recovery-authority.md#one-time-upgrade-of-a-pre-gate-live-database)
using the bundled `.output/server/recovery-authority.mjs` in the pinned TypeScript image before switching to Go.
Only the current live pre-gate database may be deliberately enrolled; an already
enrolled database with missing or mismatched authority requires recovery review,
not new enrollment. Earlier production images did not include this maintenance
entrypoint. Authenticated blocked API requests remain unavailable until the
problem is resolved and the service is restarted; they do not claim readiness.

```sh
docker compose pull
docker compose up -d --no-build
# Inspect health without dumping environment variables:
docker compose ps
```

To build reviewed source locally instead of pulling, set `HUMANENGINE_IMAGE=humanengine:local` in `.env`, then run `docker compose build` and `docker compose up -d --pull never`. Build context excludes local data, secrets and plugins. The build stage has compiler tools for native fallback; the Go runtime contains the Go server, static UI, native dependencies and support for lazy V1 workers, not the Nuxt build toolchain. Use the pinned TypeScript image for its offline enrollment/export entrypoint.

### Existing Compose installation using a data bind mount

For an existing service named `humanengine` with `./data:/app/data` and
`./plugins:/app/plugins:ro`, keep those bindings. A top-level `humanengine-data`
declaration alone does not mount that volume or make it the live database. Do
**not** replace the data bind with that unrelated named volume during this fix.

Merge the following authority additions into the existing Compose file; this
is a partial configuration, not a replacement for its administration token,
other environment, ports or security settings:

```yaml
services:
  humanengine:
    environment:
      HUMANENGINE_DB: /app/data/humanengine.sqlite
      HUMANENGINE_LOG_DIR: /app/data/logs
      HUMANENGINE_RECOVERY_AUTHORITY_DIRECTORY: /app/authority
    volumes:
      - ./data:/app/data
      - ./plugins:/app/plugins:ro
      - humanengine-authority:/app/authority
volumes:
  humanengine-authority:
```

Keep the existing image selection
`${HUMANENGINE_IMAGE:-ghcr.io/killerprojecte/humanengine:latest}`. Keep
`read_only: true`, `/tmp:rw,noexec,nosuid,size=64m`, `cap_drop: [ALL]`,
`no-new-privileges:true` and the image's nonroot `node` user. Leave any unrelated
top-level volume declarations intact; they do not replace the live `./data`.
Use the new named authority volume rather than a new host bind that Docker
could create with root ownership. Do not reuse an unrelated or stale authority
volume; already enrolled data must retain its original current authority.

Run from the **original Compose directory and the same project name** (including
the same `-p` option, if previously used). `./data` must still refer to the current
live host directory. Select an image whose Container workflow passed and which
contains the new maintenance entrypoint, preferably by immutable digest; pulling
an older `latest` before that image is published will not add the CLI. Then follow
the [bind-mount upgrade sequence](recovery-authority.md#bind-mount-upgrade-sequence)
to pull the selected image, stop every writer, privately cold-back up the actual
live data, check permissions, enroll once and restart. Never run
`docker compose down --volumes` as part of this procedure.

## Go candidate rehearsal for an existing data bind

Do not switch the backend by changing only the image in the TypeScript Compose file. The Go preview image default is `/app/data/main.sqlite` on port 3001. It does not inherit the TypeScript database and port environment variables. The optional [Go candidate override](../backend/packaging/runtime-preview/compose-go-candidate.yaml) explicitly opens `/app/data/humanengine.sqlite`, uses `/app/authority`, and listens on container port 3000. It overrides the image, command, and plugin entry list only. It does not declare a project, port mapping or volume.

Use an isolated copy of the **original Compose file** and its matching data and authority. Do not layer the standalone preview Compose files over the original service: their different logical authority volume may replace the existing mount, and their different binding may add a second host port. Before any approved cutover, match the currently running container's project, service, data bind, actual named authority, and published port against the resolved candidate. Do not print resolved credential environment. Keep the original TypeScript image, command and plugin configuration for rollback, and stop all writers before switching. The override expects a tested local Go image; use `--no-build --pull never` for the disposable rehearsal rather than rebuilding or pulling the original service's default.

If you use SnowLuma, check its transport and the saved-credential indicators in the current TypeScript settings before copying the database. WebSocket needs the action credential; signed HTTP needs the action and event-signing credentials. A working TypeScript connection is not enough: it can still be using legacy environment references that the independent Go package does not read. If a required credential is not saved, enter it in TypeScript's existing write-only settings, verify the indicator and reconnect before taking the cold copy. Keep the same data, credential key, and authority for rollback. No credential values are needed in the rehearsal report.

The hosted rehearsal boots an external-only Go image with an empty catalog on a disposable copy of the original resource layout. It then mounts one read-only package per installed ID, converts synthetic SnowLuma environment references to saved credentials in TypeScript, and verifies the credentials through a signed loopback exchange in Go without those environment variables. The pinned TypeScript image also reconnects after rollback without them. It checks that all legs retain the same data path, authority, and port and never create a parallel `main.sqlite`. Chromium and rollback receipts compare the exact Go image ID and the hashes of the same four package manifests and WASM files. Trigger the paired proofs with the optional workflow-dispatch input on the Go branch. No image is published and nothing is switched in production.

## Verification and limits

`node scripts/container-smoke.mjs <locally-loaded-image>` creates a uniquely named disposable Compose project. It verifies authenticated health, unauthenticated rejection, nonroot native SQLite/vector/image processing, settings and media persistence through restart **and recreation**, and graceful shutdown. Cleanup removes only that test project's volume. The workflow publishes the exact tested image, pulls its registry digest back, and checks its image identity before advancing `latest`.

Local authoring environments without Docker cannot claim local container execution; the GitHub-hosted workflow provides the actual image/Compose run. Live provider and QQ compatibility remain separate checks. Upstream dependency risks and observed production exposure are tracked in [security notes](../SECURITY.md), not represented as a clean audit.

References: [GitHub image publishing](https://docs.github.com/en/actions/tutorials/publish-packages/publish-docker-images), [GHCR access](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry), [Compose environment configuration](https://docs.docker.com/compose/how-tos/environment-variables/set-environment-variables/), [official Node images](https://hub.docker.com/_/node).
