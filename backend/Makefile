.PHONY: plugin-layout-check unbundled-plugin-graph-check external-only-plugin-graph-check clean-wasm clean
.PHONY: test build wasm bundle test-bundle test-sqlite-profile test-projection-source-free native-icu-fetch native-icu-builder-test native-icu-build native-icu-test native-icu-source-free

# Native ICU is opt-in: default build/startup and the TypeScript image are unchanged.
ICU_WORK_DIR ?= $(CURDIR)/.native-build/icu
ICU_ARCHIVE ?= $(ICU_WORK_DIR)/node-v24.22.1.tar.xz
ICU_PROOF_ROOT ?= $(ICU_WORK_DIR)/source-free
PYTHON ?= python3

test: test-runtime-preview-profile
	go test -race -tags sqlite_fts5 ./...
	go vet -tags sqlite_fts5 ./...

build:
	go build -tags sqlite_fts5 -o bin/humanengine ./cmd/humanengine

plugin-layout-check: unbundled-plugin-graph-check external-only-plugin-graph-check
	python3 plugins/check-layout.py

# Check import paths, actual package paths and local module replacements.
SNOW_FREE_TAGS ?= sqlite_fts5,humanengine_icu
unbundled-plugin-graph-check:
	@deps=$$(go list -buildvcs=false -tags '$(SNOW_FREE_TAGS)' -deps -f '{{.ImportPath}} {{.Dir}}{{with .Module}}{{with .Replace}} {{.Dir}}{{end}}{{end}}' ./cmd/humanengine) || exit $$?; \
	if printf '%s\n' "$$deps" | grep -E '/plugins/snowluma(/|[[:space:]]|$$)'; then \
		echo 'SnowLuma-free command depends on SnowLuma' >&2; exit 1; \
	fi

# The external-only host must not statically link any plugin resource or policy.
external-only-plugin-graph-check:
	@deps=$$(go list -buildvcs=false -tags 'sqlite_fts5,humanengine_icu' -deps -f '{{.ImportPath}} {{.Dir}}{{with .Module}}{{with .Replace}} {{.Dir}}{{end}}{{end}}' ./cmd/humanengine) || exit $$?; \
	if printf '%s\n' "$$deps" | grep -E '/plugins/(typing-delay|web-read|web-search|snowluma|metadata)(/|[[:space:]]|$$)'; then \
		echo 'External-only command depends on a plugin' >&2; exit 1; \
	fi

clean: clean-wasm
	rm -f bin/humanengine

clean-wasm:
	rm -f $(foreach plugin,$(WASM_PLUGINS),plugins/$(plugin)/dist/$(plugin).wasm)

WASM_PLUGINS := typing-delay web-read web-search snowluma

wasm:
	@set -e; for plugin in $(WASM_PLUGINS); do \
		mkdir -p "plugins/$$plugin/dist"; \
		CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -buildmode=c-shared -ldflags='-s -w' \
			-o "plugins/$$plugin/dist/$$plugin.wasm" "./plugins/$$plugin/wasm"; \
	done

bundle: wasm
	go build -trimpath -tags sqlite_fts5,bundled_wasm -o bin/humanengine ./cmd/humanengine
	cd .. && node backend/tests/bundled-source-free.mjs backend/bin/humanengine

test-bundle: wasm
	go test -tags sqlite_fts5,bundled_wasm ./internal/plugins -run TestDistributedArtifactsLoadWithoutSources
	go test -race -tags sqlite_fts5,bundled_wasm ./internal/httpapi -run '^TestTyping(Builtin|External)RealWASMAndPendingCancellation$$'

# Fetch and verify only when the configured archive is absent. The builder also
# verifies an existing archive; a mismatched artifact never silently updates.
$(ICU_ARCHIVE):
	$(PYTHON) native/icu/fetch.py --archive "$(ICU_ARCHIVE)"

native-icu-fetch:
	$(PYTHON) native/icu/fetch.py --archive "$(ICU_ARCHIVE)"

native-icu-builder-test:
	PYTHONDONTWRITEBYTECODE=1 $(PYTHON) -B native/icu/test_build.py -v
	PYTHONDONTWRITEBYTECODE=1 $(PYTHON) -B native/icu/test_fetch.py -v

native-icu-build: native-icu-builder-test $(ICU_ARCHIVE)
	$(PYTHON) native/icu/build.py --archive "$(ICU_ARCHIVE)" --work-dir "$(ICU_WORK_DIR)"

# The explicit launcher gate verifies exact execution, not just a green package
# with native acceptance accidentally absent. Both native invocations use the
# checkout and lockfile-installed dependencies provided by the CI job's npm ci.
NATIVE_TEST_ENV = REQUIRE_ICU=1 HE_SOURCE_ROOT="$(abspath ..)" HE_IMAGE_LIBRARY="$(IMAGE_LIBRARY)" HUMANENGINE_VIPS_LIBRARY="$(IMAGE_LIBRARY)"

# The uncached gate above runs every preview test. Keep the full app suite
# under race with headroom for the slower hosted runner.
NATIVE_RUNTIME_PREVIEW_TESTS := ^TestRuntimePreview
native-icu-test: native-runtime-preview-test
	. "$(ICU_WORK_DIR)/env.sh" && $(NATIVE_TEST_ENV) go test -timeout 20m -race -tags sqlite_fts5,humanengine_icu,bundled_wasm -skip '$(NATIVE_RUNTIME_PREVIEW_TESTS)' ./...
	. "$(ICU_WORK_DIR)/env.sh" && go vet -tags sqlite_fts5,humanengine_icu,bundled_wasm ./...

native-icu-source-free: native-icu-build
	mkdir -p "$(ICU_PROOF_ROOT)"
	@out=$$(mktemp -d "$(ICU_PROOF_ROOT)/run.XXXXXXXX") && \
	  native/icu/test-source-free.sh "$(ICU_WORK_DIR)" "$$out" && \
	  echo "Native source-free proof: $$out"

# The backend must not start with SQLite projections silently unavailable.
test-sqlite-profile:
	cd .. && node backend/tests/sqlite-profile.mjs

# Real guarded SQLite FTS operations without Node, compiler or source directory.
test-projection-source-free:
	./tests/projection-source-free.sh

.PHONY: installation-bundle-check native-installation-check
installation-bundle-check:
	$(PYTHON) scripts/prepare-sqlite-vec.py --check
	go test -race -tags sqlite_fts5,bundled_sqlite_vec ./internal/vectorasset ./internal/installation
	sh tests/installation-source-free.sh

native-installation-check: native-icu-build
	. "$(ICU_WORK_DIR)/env.sh" && HUMANENGINE_TEST_REQUIRE_ICU=1 go test -race -tags sqlite_fts5,bundled_sqlite_vec,humanengine_icu ./internal/installation ./internal/vectorasset
	. "$(ICU_WORK_DIR)/env.sh" && HUMANENGINE_EXTRA_BUILD_TAGS=humanengine_icu sh tests/installation-source-free.sh

.PHONY: native-image-check
# Verification uses the lockfile-pinned official artifact already installed by
# npm ci. This target does not publish or bundle the shared object.
IMAGE_LIBRARY ?= $(abspath ../node_modules/@img/sharp-libvips-linux-x64/lib/libvips-cpp.so.8.18.7)
export HUMANENGINE_VIPS_LIBRARY ?= $(IMAGE_LIBRARY)
export HE_IMAGE_LIBRARY ?= $(IMAGE_LIBRARY)
IMAGE_PROOF_ROOT ?= $(or $(RUNNER_TEMP),$(TMPDIR),/tmp)/humanengine-image-proofs
native-image-check:
	$(PYTHON) tests/check-image-trace-test.py
	HUMANENGINE_VIPS_LIBRARY="$(IMAGE_LIBRARY)" HUMANENGINE_RUN_LARGE_IMAGE_BOUNDARY=1 VIPS_CONCURRENCY=1 go test -race -tags sqlite_fts5,bundled_sqlite_vec ./internal/imagecodec ./internal/memeservice
	go vet -tags sqlite_fts5,bundled_sqlite_vec ./internal/imagecodec ./internal/memeservice ./cmd/imagecodec-probe
	@mkdir -p "$(IMAGE_PROOF_ROOT)" && out=$$(mktemp -d "$(IMAGE_PROOF_ROOT)/run.XXXXXXXX") && \
	  HUMANENGINE_VIPS_LIBRARY="$(IMAGE_LIBRARY)" HUMANENGINE_IMAGE_REQUIRE_TRACE=1 HUMANENGINE_IMAGE_PROOF_DIR="$$out/proof" sh tests/image-source-free.sh

.PHONY: test-runtime-preview-profile native-runtime-preview-test
# Keep dependency-free refusal/bind/authority checks in the ordinary profile.
# Unset native fixture paths so a developer's shell cannot mask a profile leak.
test-runtime-preview-profile:
	@set -eu; log=$$(mktemp); trap 'rm -f "$$log"' EXIT; status=0; \
	  env -u HE_SOURCE_ROOT -u HE_IMAGE_LIBRARY -u REQUIRE_ICU go test -json -race -count=1 -tags sqlite_fts5 ./cmd/humanengine -run '^TestRuntimePreview' > "$$log" || status=$$?; \
	  cat "$$log"; test "$$status" = 0 && $(PYTHON) tests/check-runtime-preview-profile.py default "$$log"

# Native startup checks pinned libvips/sqlite-vec, real ICU and all builtins.
# Node resolution uses PATH populated by actions/setup-node; no fake executable.
native-runtime-preview-test: native-icu-build wasm
	@set -eu; . "$(ICU_WORK_DIR)/env.sh"; log=$$(mktemp); trap 'rm -f "$$log"' EXIT; status=0; \
	  $(NATIVE_TEST_ENV) go test -json -race -count=1 -tags sqlite_fts5,humanengine_icu,bundled_wasm ./cmd/humanengine -run '$(NATIVE_RUNTIME_PREVIEW_TESTS)' > "$$log" || status=$$?; \
	  cat "$$log"; test "$$status" = 0 && $(PYTHON) tests/check-runtime-preview-profile.py native "$$log"

# Opt-in external HTTP preview. The packaged pair is never tracked in Git.
SNOW_HTTP_PACKAGE_DIR ?= plugins/snowluma/dist/portable-http
.PHONY: wasm-snowluma-http-preview
wasm-snowluma-http-preview:
	mkdir -p "$(SNOW_HTTP_PACKAGE_DIR)"
	CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -buildmode=c-shared -ldflags='-s -w' \
		-o "$(SNOW_HTTP_PACKAGE_DIR)/snowluma-http.wasm" ./plugins/snowluma/portable-http
	python3 -c 'import hashlib,json,pathlib,sys; p=pathlib.Path(sys.argv[1]); m=json.loads(pathlib.Path("plugins/snowluma/portable-http/manifest.json").read_text()); m["artifactSha256"]=hashlib.sha256((p/m["artifact"]).read_bytes()).hexdigest(); (p/"snowluma-http.v2.json").write_text(json.dumps(m,indent=2)+"\n")' "$(SNOW_HTTP_PACKAGE_DIR)"

# Independent send-delay package. Emit the manifest and digest beside the guest.
TYPING_DELAY_PACKAGE_DIR ?= plugins/typing-delay/dist/external
.PHONY: wasm-typing-delay-package
wasm-typing-delay-package:
	mkdir -p "$(TYPING_DELAY_PACKAGE_DIR)"
	CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -buildmode=c-shared -ldflags='-s -w' \
		-o "$(TYPING_DELAY_PACKAGE_DIR)/typing-delay.wasm" ./plugins/typing-delay/wasm
	$(PYTHON) -c 'import hashlib,json,pathlib,sys; p=pathlib.Path(sys.argv[1]); m=json.loads(pathlib.Path("plugins/typing-delay/manifest.json").read_text()); m["artifact"]="typing-delay.wasm"; m["artifactSha256"]=hashlib.sha256((p/m["artifact"]).read_bytes()).hexdigest(); (p/"typing-delay.v2.json").write_text(json.dumps(m,indent=2)+"\n")' "$(TYPING_DELAY_PACKAGE_DIR)"

# Separate opt-in webpage GET guest, not the experimental structured/send guest.
WEB_READ_GET_PACKAGE_DIR ?= plugins/web-read/dist/public-get
.PHONY: wasm-web-read-get-package
wasm-web-read-get-package:
	mkdir -p "$(WEB_READ_GET_PACKAGE_DIR)"
	CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm go build -tags web_read_public_get -trimpath -buildvcs=false -buildmode=c-shared -ldflags='-s -w' \
		-o "$(WEB_READ_GET_PACKAGE_DIR)/web-read.wasm" ./plugins/web-read/wasm
	$(PYTHON) -c 'import hashlib,json,pathlib,sys; p=pathlib.Path(sys.argv[1]); m=json.loads(pathlib.Path("plugins/web-read/manifest.json").read_text()); m.update(artifact="web-read.wasm", toolWire="public-get-v1", description="Read public webpages and retrieve original bytes from the turn cache."); m["artifactSha256"]=hashlib.sha256((p/m["artifact"]).read_bytes()).hexdigest(); (p/"web-read.v2.json").write_text(json.dumps(m,indent=2)+"\n")' "$(WEB_READ_GET_PACKAGE_DIR)"

# Explicit external packages. Generated outputs belong outside Git.
WEB_SEARCH_PROFILE ?= structured-profile.json
.PHONY: wasm-web-search-structured-package wasm-web-search-bing-package
wasm-web-search-bing-package:
	$(MAKE) wasm-web-search-structured-package WEB_SEARCH_PROFILE=bing-profile.json WEB_SEARCH_STRUCTURED_PACKAGE_DIR="$(WEB_SEARCH_BING_PACKAGE_DIR)"
wasm-web-search-structured-package:
	@test -n "$(WEB_SEARCH_STRUCTURED_PACKAGE_DIR)" || { echo "Set WEB_SEARCH_STRUCTURED_PACKAGE_DIR" >&2; exit 2; }
	mkdir -p "$(WEB_SEARCH_STRUCTURED_PACKAGE_DIR)"
	CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -buildmode=c-shared -ldflags='-s -w' -o "$(WEB_SEARCH_STRUCTURED_PACKAGE_DIR)/web-search.wasm" ./plugins/web-search/wasm
	$(PYTHON) -c 'import hashlib,json,pathlib,sys; p=pathlib.Path(sys.argv[1]); r=pathlib.Path("plugins/web-search"); m=json.loads((r/"manifest.json").read_text()); profile=json.loads((r/sys.argv[2]).read_text()); m["configSchema"]["properties"]={k:m["configSchema"]["properties"][k] for k in profile.pop("properties")}; m.update(profile,artifact="web-search.wasm"); m["artifactSha256"]=hashlib.sha256((p/m["artifact"]).read_bytes()).hexdigest(); (p/"web-search.v2.json").write_text(json.dumps(m,indent=2)+"\n")' "$(WEB_SEARCH_STRUCTURED_PACKAGE_DIR)" "$(WEB_SEARCH_PROFILE)"

# The structured public-request wire exposes GET/HEAD/OPTIONS, never staged sends.
WEB_READ_REQUEST_PACKAGE_DIR ?= plugins/web-read/dist/public-request
.PHONY: wasm-web-read-request-package
wasm-web-read-request-package:
	$(MAKE) wasm-web-read-get-package WEB_READ_GET_PACKAGE_DIR="$(WEB_READ_REQUEST_PACKAGE_DIR)"
	$(PYTHON) -c 'import json,pathlib,sys; p=pathlib.Path(sys.argv[1])/"web-read.v2.json"; m=json.loads(p.read_text()); m.update(toolWire="public-request-v1", description="Public structured GET, HEAD and OPTIONS plus readable webpages. Stream encoded responses to the turn cache."); p.write_text(json.dumps(m,indent=2)+"\n")' "$(WEB_READ_REQUEST_PACKAGE_DIR)"

# Image-owned packages: update with the image without linking any guest into the host.
.PHONY: wasm-distribution-packages
wasm-distribution-packages:
	@test -n "$(DISTRIBUTION_PLUGIN_DIR)" || { echo "Set DISTRIBUTION_PLUGIN_DIR" >&2; exit 2; }
	$(MAKE) wasm-snowluma-http-preview SNOW_HTTP_PACKAGE_DIR="$(DISTRIBUTION_PLUGIN_DIR)"
	$(MAKE) wasm-typing-delay-package TYPING_DELAY_PACKAGE_DIR="$(DISTRIBUTION_PLUGIN_DIR)"
	$(MAKE) wasm-web-read-request-package WEB_READ_REQUEST_PACKAGE_DIR="$(DISTRIBUTION_PLUGIN_DIR)"
	$(MAKE) wasm-web-search-structured-package WEB_SEARCH_PROFILE=routed-profile.json WEB_SEARCH_STRUCTURED_PACKAGE_DIR="$(DISTRIBUTION_PLUGIN_DIR)"
