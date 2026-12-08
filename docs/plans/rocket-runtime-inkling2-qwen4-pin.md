# rocket-runtime: llama.cpp pin bump for Inkling 2 Mini + Qwen4-35B-A3B

**Goal:** Bump the `rocket-runtime` lab image so the embed/LLM lab can run the new
Inkling 2 Mini (looped transformer) and Qwen4-35B-A3B (MoE with engram/PLE tables),
then refresh the lab bench jobs around the new build.

**Status:** APPROVED 2026-12-06 and implemented. Decisions: pin **b13041**
(`56354d96…`); **both** new models in the LLM bench at smallest quants (board is
**32 GB**); **one commit**, tag **`rocket-runtime-v0.2.0`**. Workflow-smoke-test
deferred (not in the approved file list).

---

## Findings (research, 2026-12-06)

### What the current pin lacks

Current pin: `llama.cpp 465e49b9cea78a68b9c244ffb48d0ee24a82873d` (2026-09-06,
`GGML_BACKEND_API_VERSION` 2). Everything below landed after it:

| Feature | PR(s) | Merged |
|---|---|---|
| Inkling 2 arch (`inkling2`, text+vision) | #32217 | 2026-11-14 |
| Inkling 2 looped layers (`inkling2_loop`) | (in #32217; fixes #32704) | 2026-11-14/21 |
| Inkling 2 Mini | #32694 | 2026-11-20 |
| Inkling 2 Mini fixes (clip, graph, DFlash2) | #32940, #32948, #33073 | 2026-11-24…26 |
| Inkling 2 DSpark speculator | #32218 | 2026-11-24 |
| **Qwen4-35B-A3B** (via `qwen4exp` path + `Qwen4-35B-A3B.jinja`) | #33626 | 2026-12-03 |
| qwen4exp control vectors / MTP fixes | #33786, #33702 | 2026-12-05 |
| Engram/PLE lazy offload: `-lzm/--lazy-mode on\|auto\|off`, `--ple/--shard` (external PLE files, "may live anywhere, including on different drives") | #31185 + lazy machinery | 2026-11-09+ |
| `llama-bench` native `--repack <0\|1>` (sweepable, CSV field) | — | present at b13041 |

Verified at candidate pin `b13041`: `LLM_ARCH_INKLING2`, `LLM_ARCH_INKLING2_LOOP`,
`LLM_ARCH_QWEN4EXP` in `src/llama-arch.cpp`; `-lzm` + `--ple/--shard` in
`common/arg.cpp`; `-lzm` accepted by `tools/llama-bench`; targets
`llama-bench`/`llama-cli`/`llama-server` all still exist (`LLAMA_STANDALONE=ON`
defaults `LLAMA_BUILD_SERVER` ON, which gates cli+server subdirs).

Note: Qwen4-35B-A3B is *not* a separate `qwen4` enum — #33626 implements it on the
existing `qwen4exp` code path (HF config: `Qwen4MoeForConditionalGeneration`).

### ABI constraint — the ggml-rocket bump is mandatory, not optional

- Pinned llama.cpp = API **v2**; master/b13041 = API **v3** (v3 since b11351).
- Current `ggml-rocket fb3f14e6` was pinned to match v2 (per this dir's README).
  Against a v3 host its `.so` is refused at load: `incompatible API version
  (backend: 2, current: 3)`.
- Latest ggml-rocket main `320772147108a50630d6cbcb6cbf6e2d48cf68b2` (2026-12-01):
  checked against API v2 **and** v3, handles the ggml 1.0.0 op renumbering
  (`MUL_MAT` 29→28), and has `upstream-hosts.yml` CI that builds+loads the backend
  against **current llama.cpp master** with `-DGGML_ROCKET_STRICT_ABI=ON` on every
  push and Mondays 06:23 UTC. Last run: **success** on 2026-12-01 against master
  between v1.1.0 (Nov 26) and v1.1.1 (Dec 4).

### Candidate llama.cpp pins

| Option | SHA | Date | Notes |
|---|---|---|---|
| **b13041 (recommended)** | `56354d960f6da37d0de1d52f3cc5254b24298423` | 2026-12-07 | Latest release tag; contains every PR above incl. Dec 5 qwen4exp fixes |
| v1.1.1 | `731c011799cf4944c5655e333ff055c5b6a29902` | 2026-12-04 | Versioned release; misses Dec 5 qwen4exp fixes; also newer than last ggml-rocket CI verification |
| master HEAD | `90a6562cd4bdf1b920af4e129f37ca3ef0347684` | 2026-12-07 | Not reproducible-by-tag; no advantage over b13041 today |

There is **no** pin that has Qwen4 support and falls inside the Dec 1 ggml-rocket
CI window — any Qwen4-capable pin is ≥ Dec 3. Mitigation: the image builds
ggml-rocket against the pinned llama.cpp tree (`HOST_DIR=/src/llama.cpp`), so an
ABI drift fails the *build* loudly rather than breaking silently at runtime.

### Model sizes (bench feasibility)

- **Inkling-2-Mini** (`ggml-org/Inkling-2-Mini-GGUF`): IQ4_NL **17.63 GB** (single
  file), NVFP4 17.63 GB, Q8_0 27.82 GB, BF16 52.23 GB. Model card: ~20 GB
  checkpoint, "multimodal autoregressive **looped transformer**", 3 loop passes →
  5.4B effective active params, **32 GB+ memory recommended**.
- **Qwen4-35B-A3B** (`unsloth/Qwen4-35B-A3B-GGUF`, created 2026-12-03): all main
  quants are 2-shard splits. UD-IQ1_S **21.27 GB**, UD-Q4_K_XL **36.24 GB**,
  Q8_0 59.99 GB. The engram/PLE n-gram tables dominate the size — this is exactly
  what `-lzm` (lazy/engram offload) exists for.
- Implication: on a 16 GB board neither model fits resident; on 32 GB, Inkling-2-Mini
  IQ4_NL fits and Qwen4 only at IQ1_S and tight. **Board RAM is an open question.**
- NPU coverage caveat: ggml-rocket claims ggml *ops*, not architectures. Ops new to
  these models (e.g. the KV-row-list flash attention Inkling's hybrid attention
  uses) will decline to NPU and fall back to CPU until ggml-rocket adds them. The
  NPU bench arm then measures *partial* offload — a finding, not a failure.

### Build-system deltas at b13041 (Dockerfile-relevant)

- `-DLLAMA_CURL=ON` → `llama_option_depr(WARNING)`; remove the flag (curl auto).
  `libcurl4-openssl-dev` in the build stage also brings `libssl-dev`, so
  `LLAMA_OPENSSL` (default ON) has its headers.
- New standalone-build defaults worth pinning for a lean, hermetic image:
  `-DLLAMA_BUILD_APP=OFF` (unified binary, default ON),
  `-DLLAMA_USE_PREBUILT_UI=OFF` (server UI fetched from HF bucket "when available").
  `LLAMA_BUILD_HTML` only affects EMSCRIPTEN — ignore.
- Shared-lib layout: the collect step does `cp build/bin/*.so*`. Verify at build
  time that `libggml-cpu.so` etc. still land in `build/bin` with the new tree; if
  not, the runtime dies with "CPU backend is not loaded" — adjust the copy step
  (e.g. `find build -name '*.so*' -exec cp -a {} /opt/llama/ \;`).

---

## Proposed changes

### 1. `containers/rocket-runtime/Dockerfile`

```diff
-ARG GGML_ROCKET_REF=fb3f14e6b0873911af5d209f15f3b84393afbd54
+ARG GGML_ROCKET_REF=320772147108a50630d6cbcb6cbf6e2d48cf68b2
 ...
-ARG LLAMACPP_REF=465e49b9cea78a68b9c244ffb48d0ee24a82873d
+ARG LLAMACPP_REF=56354d960f6da37d0de1d52f3cc5254b24298423
```

llama.cpp cmake step:

```diff
     -DCMAKE_BUILD_TYPE=Release \
     -DGGML_BACKEND_DL=ON -DBUILD_SHARED_LIBS=ON \
     -DGGML_NATIVE=OFF -DGGML_CPU_ARM_ARCH=armv8.2-a+fp16+dotprod \
-    -DLLAMA_CURL=ON -DLLAMA_BUILD_TESTS=OFF -DLLAMA_BUILD_EXAMPLES=OFF \
+    -DLLAMA_BUILD_TESTS=OFF -DLLAMA_BUILD_EXAMPLES=OFF \
+    -DLLAMA_BUILD_APP=OFF -DLLAMA_USE_PREBUILT_UI=OFF \
```

ggml-rocket cmake step — add strict ABI (mirrors upstream CI; turns an unaudited
API version from warning into build failure):

```diff
         -DGGML_ROCKET_DL=ON \
+        -DGGML_ROCKET_STRICT_ABI=ON \
         -DHOST_DIR=/src/llama.cpp \
```

Unchanged: `ROCKET_USERSPACE_REF`, `PATCHES_REF` (rocket-userspace pin unchanged,
so its expected uAPI header is unchanged).

Also update the header comment block (it describes the vendored build + pins).

### 2. `containers/rocket-runtime/README.md`

- Pinned-upstream-sources table: new llama.cpp + ggml-rocket refs.
- Replace the "deliberately contemporaneous … API version 2" paragraph: pins are now
  API v3 / ggml-rocket 3207721 (v2+v3, ggml 1.0.0-aware), with ggml-rocket's
  `upstream-hosts.yml` (push + Mondays 06:23 UTC, STRICT_ABI) as the upstream
  canary; the image build itself re-validates the ABI because the backend compiles
  against the pinned tree.

### 3. Lab manifests (image ref `v0.1.0` → new tag, 3 places)

- `cluster/apps/lab/embed/app/deployment.yaml` (init container + llama-server)
- `cluster/apps/lab/embed/bench/bench-job.yaml`
- `cluster/apps/lab/llm/bench/llm-bench-job.yaml`

Bench-job content updates (same change or follow-up, see Open questions):

- **embed bench:** the stale comments ("this llama-bench rejects `--repack`",
  "Q8_0 arm silently stays on CPU") are obsolete — b13041's llama-bench has native
  `--repack <0|1>`. Switch the NPU arm from the `LLAMA_ARG_REPACK=0` env hack to
  `--repack 0` (env still works; flag is cleaner and shows in CSV), and optionally
  add a `--repack 0,1` sweep so the Q8_0 models finally get a real NPU measurement.
- **llm bench:** optionally add the two new models (pending RAM answer):
  - `Inkling-2-Mini-IQ4_NL.gguf` from `ggml-org/Inkling-2-Mini-GGUF` (single file,
    17.6 GB) — CPU arm always; NPU arm expected partial (new ops decline).
  - `Qwen4-35B-A3B` UD-IQ1_S or UD-Q4_K_XL from `unsloth/Qwen4-35B-A3B-GGUF`
    (2 shards/quant → loop must download both shards into one dir and pass shard-1
    path to `-m`; llama.cpp auto-resolves siblings).
  - Add a `-lzm on` (engram lazy offload) arm for whichever models are added —
    that is the headline feature being exercised on this hardware.
  - Note: `activeDeadlineSeconds: 10800` may need raising if 20+ GB downloads join
    the sweep on a cold PVC.

### 4. Build & publish

- Commit to `main`, then tag `rocket-runtime-v0.2.0` (or `workflow_dispatch` with
  `version=v0.2.0`) → `.github/workflows/rocket-runtime.yaml` builds on
  `ubuntu-26.04-arm` and pushes `ghcr.io/lambchop4prez/rocket-runtime:v0.2.0`.
- Optional (recommended): mirror ggml-rocket's `load.c` smoke test into the
  workflow — after build, load `/opt/rocket/libggml-rocket.so` through ggml's
  loader and fail the job if the host refuses it. Catches ABI drift at publish
  time instead of on-node. (No NPU on the runner; the loader check works
  device-less — upstream CI proves it.)

### 5. Rollout (user runs cluster commands)

1. `kubectl -n lab delete job embed-lab-bench llm-lab-bench` — Job specs are
   immutable; Flux cannot patch a completed Job's image, so delete-then-recreate
   is how the new image rolls in (no TTL set, so Flux won't have recreated them).
2. `kubectl -n lab rollout restart deploy/embed-lab` (or let Flux reconcile the
   bumped deployment) — embed server picks up v0.2.0.
3. Watch: `kubectl -n lab logs -f job/embed-lab-bench`.

---

## Validation

1. **Build:** workflow green on arm64. Watch for: ggml-rocket compile against
   b13041 ggml (STRICT_ABI), `.so` layout for the `/opt/llama` collect step.
2. **Smoke in image:** `docker run --rm <img> llama-bench --help` → shows
   `--repack`, `-lzm`; `llama-server --version` → b13041.
3. **Backend load (on-node, no model needed):**
   `GGML_BACKEND_PATH=/opt/rocket/libggml-rocket.so llama-bench -m <any small gguf> -p 16 -n 0`
   → no `incompatible API version` / `op ordinal` refusal; NPU arm pp rate > CPU arm.
4. **New archs load (CPU arm):** Inkling-2-Mini IQ4_NL and a Qwen4 quant start
   without `unknown architecture`; `-lzm on` variant starts too.
5. **Bench jobs:** both complete with `status=0`; Flux Kustomizations healthy.

## Risks / tradeoffs

- **ABI drift window:** ggml-rocket@3207721 last CI-verified 2026-12-01; b13041 is
  6 days newer. Fails loudly at build if drifted. Fallback: v1.1.1 pin (still ≥
  Dec 3, same window) or wait for the Mon 06:23 UTC upstream CI run against current
  master.
- **RAM feasibility:** unresolved — see Open questions. Worst case: ship the image
  bump first, add models to the sweep in a second change once the board's capacity
  is confirmed.
- **Partial NPU offload** for the new archs (op-level claiming) — expected; the
  bench numbers will show which ops still fall back to CPU. That's data, not breakage.
- **Split-shard downloads** in the bench loop add failure modes (partial shard →
  corrupt load); the `if [ ! -s "$f" ]` guard needs to check *all* shards.
- Embed app is a live service: bumping its image restarts the embed server
  (Recreate strategy) — brief outage of the lab embedding endpoint.

## Open questions — RESOLVED 2026-12-06

1. **Pin:** b13041 `56354d96…` ✓
2. **Bench sweep:** both models added now at smallest quants; board is 32 GB ✓
   (Inkling-2-Mini IQ4_NL 17.6 GB single file; Qwen4-35B-A3B UD-IQ1_S 21.3 GB
   two shards; both with a `-lzm off,on` engram lazy-offload sweep)
3. **Ship:** one commit (Dockerfile + README + all 3 manifests), tag
   `rocket-runtime-v0.2.0` ✓

## Post-mortem: the first v0.2.0 build failed

The build failed at the ggml-rocket compile, not the ggml ABI (llama.cpp b13041
built clean): ggml-rocket 3207721 needs `rocket_f32_dst`,
`rocket_matmul_fp16_stream_f32`, `rocket_matmul_fp16_prepacked_f32` and
`ROCKET_E_RANGE` — all added to rocket-userspace on 2026-12-01 (the fp16
matmul destination batch), missing from the Dockerfile's stale `1a181cd6` pin.
**Lesson:** ggml-rocket's CI
checks rocket-userspace out from main, so its green builds mask a stale userspace
pin downstream — bump the two together, always (README now says so). Fix:
`ROCKET_USERSPACE_REF` → `12254e48` (userspace main head; ggml-rocket@3207721's
CI passed against it 2026-12-07). No new build deps; `patches` uAPI header pin
unchanged (the BO-range ioctls carry `#ifndef` fallbacks, runtime-probed).
Rebuilt via tag move (nothing published from the broken tag): run
https://github.com/lambchop4prez/network/actions/runs/47982579680 — success,
`ghcr.io/lambchop4prez/rocket-runtime:v0.2.0` digest
`sha256:3e86345cfeb3689c6909b8cbd0f55b9903b34282527d23a095a744a201eaa1cc`.
Rollout note: the RWO models PVC forced scaling `deploy/embed-lab` to 0 replicas
while the bench Jobs hold the PVC/NPU; Flux reconciles it back afterwards.