# Vendored libraries

Downloaded with curl on 2026-10-18; no npm, no bundler (DESIGN §17.5).

| File | Package | Version | URL | License |
|---|---|---|---|---|
| `preact.module.js` | preact | 10.29.8 | https://cdn.jsdelivr.net/npm/preact@10.29.8/dist/preact.module.js | MIT, `LICENSE-preact` (https://cdn.jsdelivr.net/npm/preact@10.29.8/LICENSE) |
| `hooks.module.js` | preact/hooks | 10.29.8 | https://cdn.jsdelivr.net/npm/preact@10.29.8/hooks/dist/hooks.module.js | MIT, `LICENSE-preact` |
| `htm.module.js` | htm | 3.1.1 | https://cdn.jsdelivr.net/npm/htm@3.1.1/dist/htm.module.js | Apache-2.0, `LICENSE-htm` (https://cdn.jsdelivr.net/npm/htm@3.1.1/LICENSE) |
| `maplibre-gl.mjs`, `maplibre-gl-worker.mjs`, `maplibre-gl.css` | maplibre-gl | 6.19.0 | https://registry.npmjs.org/maplibre-gl/-/maplibre-gl-6.19.0.tgz, `package/dist/` | BSD-3-Clause, `LICENSE-maplibre` (`package/LICENSE.txt`) |
| `katex.mjs` | katex | 0.19.1 | https://registry.npmjs.org/katex/-/katex-0.19.1.tgz, `package/dist/katex.mjs` | MIT, `LICENSE-katex` (`package/LICENSE`) |

MapLibre GL JS was added on 2026-11-22 (DESIGN §30.12). The tarball matched the
registry's `integrity` (sha512) before unpacking. SHA-256:

| File | Upstream (in the tarball) | Vendored |
|---|---|---|
| `maplibre-gl-6.19.0.tgz` | `8a0648e7a1f3baf757f3a9d994c3fdc7383ea0ebfc52ce1e90f3e7264dc9a20f` | |
| `maplibre-gl.mjs` | `01590c9875ea5bb0e8cdc534479f607f7d1695ca5debbccaf730edf5fa5f39e5` | `c3255d4ab4d0e1e182d3db89554d5b07108ca63931126beeeb8fa13c5559f81e` |
| `maplibre-gl-worker.mjs` | `c8564c4a4147326a587c9cc4c2a871c4b02a6c37c3f1ea51da55be3220d4b112` | `806927955082e0d5b5c970ccef2b7c059f7f955397ab782128d6333490c34caa` |
| `maplibre-gl.css` | `a90798a1953017790e590f7e1bd35ff103a8a4263972cb47290b78adf86f8c20` | same |
| `LICENSE-maplibre` | `ee5fc05a0677eaf69601d2c7db0d9ecd6cc27c3abc1d0733bc9ed34707cf8ef2` | same |

The main module finds its worker next to itself (`import.meta.url`), so the two `.mjs`
files must stay side by side. The SPA imports them only when a map is shown
(`components/map.js`), and the service worker does not precache them.

KaTeX was added on 2026-12-01 (DESIGN §33.18). The tarball matched the registry's
`integrity` (`sha512-jG8uKntjSEcm2EpQOh0XturpPuuC9r3Sq5HLHdsFdWZT27E672SF19QEi+of0/YeOy15lDgRhKvr5614uRrEfA==`)
before unpacking. Only the ES module and the licence are vendored: the pages render
with `output: "mathml"`, which uses no inline styles, no `katex.css` and no fonts.
`katex.mjs` is unchanged (no imports, no source map comment). SHA-256:

| File | Upstream (in the tarball) | Vendored |
|---|---|---|
| `katex-0.19.1.tgz` | `24da5a599eb2fcede2e270b99a6ff48bca816beecc95feeb84e8cccbd1bb34fd` | |
| `katex.mjs` | `5f0c3749f8b28ce1a63b68de34d3950bb4aa1a9e0130865e4b09ecc9a250c8b7` | same |
| `LICENSE-katex` | `766ccc1f306c885aa45542a9846bbd0a505b27a0374f146778171c2254ce18e3` | same |

The page view imports it only when a page contains math (`kb/page_math.js`); the
service worker does not precache it.

Local changes, so the files load as plain ES modules without an import map (an
inline `<script type="importmap">` would need a CSP hash):

* `hooks.module.js`: `from"preact"` → `from"./preact.module.js"`.
* `preact.module.js`, `hooks.module.js`, `maplibre-gl.mjs`, `maplibre-gl-worker.mjs`: the
  trailing `//# sourceMappingURL=` comment is removed (the maps are not vendored).

Upgrading: download the same paths at the new version, reapply the two edits, update
this table. `TestUIModulesHaveNoBareImports` fails if a bare specifier is left.
