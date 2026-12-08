# rocket-runtime

Aarch64 inference image for the **RK3588 NPU** (Turing RK1): stock `llama.cpp`
(`llama-server`, `llama-bench`, `llama-cli`) built with a shared, DL-capable
`ggml`, plus the [`ggml-rocket`](https://github.com/gregordinary/ggml-rocket)
NPU backend as a runtime-loadable `libggml-rocket.so`.

The **same image** runs both backends — the CPU-vs-NPU switch is one variable:

```sh
# CPU baseline (no NPU backend loaded)
llama-bench -m model.gguf

# NPU: ggml dlopens the rocket backend and offloads prefill to the NPU
GGML_BACKEND_PATH=/opt/rocket/libggml-rocket.so llama-bench -m model.gguf
```

## Why this exists here

It is vendored from [`eburgueno/chat-rk1`](https://github.com/eburgueno/chat-rk1)'s
`docker/runtime/Dockerfile`. That project's README and manifests reference
`ghcr.io/eburgueno/chat-rk1/rocket-runtime:v0.1.0`, but **that package is not
anonymously pullable** — the GHCR token endpoint returns `401`, there is no
matching release tag, and no publish-workflow run. Rather than depend on an
unpublished third-party artifact, this repo builds and owns its own copy from
pinned upstream commits.

## Build & publish

Built and pushed by [`.github/workflows/rocket-runtime.yaml`](../../.github/workflows/rocket-runtime.yaml)
on GitHub's native `ubuntu-24.04-arm` runner (no QEMU):

- `workflow_dispatch` (optionally with a version), or
- pushing a `rocket-runtime-v*.*.*` git tag.

It publishes to `ghcr.io/lambchop4prez/rocket-runtime`. A local build is the
same:

```sh
docker buildx build --platform linux/arm64 -t ghcr.io/lambchop4prez/rocket-runtime:v0.1.0 containers/rocket-runtime
```

> **First publish:** GHCR packages are private by default. Make it public
> (GitHub profile → Packages → rocket-runtime → Package settings → Change
> visibility), otherwise pods get `ImagePullBackOff`. There are no
> `imagePullSecrets` anywhere in this repo, so a public package is the
> convention.

Pin consumers to the published **digest** once it exists.

## Pinned upstream sources

| Component | Repo | Ref |
|---|---|---|
| llama.cpp | `ggml-org/llama.cpp` | `56354d960f6da37d0de1d52f3cc5254b24298423` (b13041) |
| rocket-userspace | `gregordinary/rocket-userspace` | `12254e48d965abe50b643109f14f9e0f318eeac6` |
| ggml-rocket | `gregordinary/ggml-rocket` | `320772147108a50630d6cbcb6cbf6e2d48cf68b2` |
| patches (uAPI header) | `gregordinary/patches` | `314b1b34b561e0b7f92a9893798eda3f3a8abf16` |

Bump ggml-rocket and rocket-userspace **together**: ggml-rocket's CI checks
rocket-userspace out from main, so its green builds mask a stale userspace pin
here — the v0.2.0 build failed on exactly that (`rocket_f32_dst` and friends,
added 2026-12-01, missing from the pre-bump pin). The uAPI header pin is
independent: the newer BO-range ioctls the userspace sources use carry
`#ifndef` fallbacks and are runtime-probed against the kernel.

The llama.cpp pin (b13041, 2026-12-07) is the first release with Inkling 2 /
Inkling 2 Mini (looped transformer, `inkling2_loop`) and Qwen4-35B-A3B support,
plus the engram/PLE lazy offload (`-lzm/--lazy-mode`, `--ple/--shard`) and a
native `--repack` in llama-bench. It carries `GGML_BACKEND_API_VERSION` 3 (the
move happened at b11351); the ggml-rocket pin is the revision checked against API
versions 2 and 3, including the ggml 1.0.0 op renumbering. ggml-rocket's
`upstream-hosts.yml` CI rebuilds and loads the backend against current llama.cpp
master with `-DGGML_ROCKET_STRICT_ABI=ON` on every push and Mondays 06:23 UTC —
and this image compiles the backend against the pinned tree (`HOST_DIR`), so an
ABI drift fails the build loudly instead of breaking at runtime. Bump the llama.cpp
and ggml-rocket pins together.

## License

The image links `rocket-userspace` (**GPL-3.0**) and `ggml-rocket`
(**GPL-3.0-or-later**), so the built image is GPL-3.0-or-later as a whole (the
image label says so). All sources are public and pinned above, which satisfies
source availability for redistribution.

## Use in this repo

Consumed by the embedding lab: `cluster/apps/lab/embed/` (see
`docs/plans/embedding-lab-rk1-npu.md`).
