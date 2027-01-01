# HumanEngine V2 contributor guide

- HumanEngine runs on the pure Go V2 runtime (`backend/`) paired with the static Nuxt 4 SPA (`app/`) and isolated WASI/WASM V2 plugins (`backend/plugins/`). Legacy TypeScript runtime/server (`src/`, `server/`) and V1 Node plugin hosts have been permanently retired.
- Keep the interface in Nuxt UI and prefer clean, modular vertical slices. Read `design-system/humanengine/README.md` for shared tokens and component guidelines.
- Source identifiers, comments, and commit messages use English. Translation strings belong in `i18n/locales/{en,zh-CN,zh-TW}.json` with strict 3-locale parity.
- Preserve scene/person isolation, simulation isolation, recall tombstones, exact durable `recovery.Authority` intent/ACK recovery, and no restart replay.
- `openapi.json` is the canonical REST contract; regenerate `app/types/api.d.ts` via `npm run contract` and sync `backend/compatibility/openapi.json` after contract updates.
- Never commit credentials, local SQLite files, media, or raw chats. Do not echo raw transport errors or secrets in responses.
