# Vendored libraries

Downloaded with curl on 2026-10-18; no npm, no bundler (DESIGN §17.5).

| File | Package | Version | URL | License |
|---|---|---|---|---|
| `preact.module.js` | preact | 10.29.8 | https://cdn.jsdelivr.net/npm/preact@10.29.8/dist/preact.module.js | MIT, `LICENSE-preact` (https://cdn.jsdelivr.net/npm/preact@10.29.8/LICENSE) |
| `hooks.module.js` | preact/hooks | 10.29.8 | https://cdn.jsdelivr.net/npm/preact@10.29.8/hooks/dist/hooks.module.js | MIT, `LICENSE-preact` |
| `htm.module.js` | htm | 3.1.1 | https://cdn.jsdelivr.net/npm/htm@3.1.1/dist/htm.module.js | Apache-2.0, `LICENSE-htm` (https://cdn.jsdelivr.net/npm/htm@3.1.1/LICENSE) |
| `maplibre-gl.mjs`, `maplibre-gl-worker.mjs`, `maplibre-gl.css` | maplibre-gl | 6.19.0 | https://registry.npmjs.org/maplibre-gl/-/maplibre-gl-6.19.0.tgz, `package/dist/` | BSD-3-Clause, `LICENSE-maplibre` (`package/LICENSE.txt`) |
| `protomaps-basemaps.mjs` | @protomaps/basemaps | 5.7.2 | https://registry.npmjs.org/@protomaps/basemaps/-/basemaps-5.7.2.tgz, `package/dist/esm/index.js` | BSD-3-Clause, `LICENSE-protomaps` (`LICENSE.md` of github.com/protomaps/basemaps at `42ffaaa`; the tarball has none) |
| `protomaps-sprites/` | basemaps-assets `sprites/v4` | `028c18f` | https://raw.githubusercontent.com/protomaps/basemaps-assets/028c18f713baecad011301ff7a69acc39bcc2ae7/sprites/v4/ | derived from tangrams/icons, MIT, `LICENSE-tangrams-icons` (github.com/tangrams/icons `LICENSE.md`); see also `LICENSE-protomaps` |
| `protomaps-fonts/` | basemaps-assets `fonts` | `028c18f` | https://raw.githubusercontent.com/protomaps/basemaps-assets/028c18f713baecad011301ff7a69acc39bcc2ae7/fonts/ | SIL OFL 1.1, `LICENSE-noto-fonts` (`fonts/OFL.txt`) |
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

The Protomaps basemap style, sprites and glyphs were added on 2026-12-09 (DESIGN §30.12).
The npm tarball matched the registry's `integrity`
(`sha512-K1Yk6bWdULulYg+R2QRVXx4NzJZan5YQhpejEG0c1/sXruJrfPIPZuakpf3jwAgVmjIRVQwAv+yRafDeN0aaUQ==`)
before unpacking; its ES module has no imports, and the only edit is the removed
`sourceMappingURL` line. From basemaps-assets only the `light` and `dark` sprites (1x and
2x) and, for `Noto Sans Regular`, `Medium` and `Italic`, the glyph ranges 0-255, 256-511,
512-767, 8192-8447, 12288-12543 and 65280-65535 are vendored; the hub answers any other
range or font with an empty glyph set, and kana and kanji come from the browser's fonts.
`components/map.js` imports the module with MapLibre; the service worker precaches none of
`vendor/protomaps-*`. SHA-256:

| File | Upstream | Vendored |
|---|---|---|
| `basemaps-5.7.2.tgz` | `2d5d41b29cdd2364f7092ad439bd9d170b4f38cbec8858cefbe84d0f98125ce6` | |
| `protomaps-basemaps.mjs` | `9d6ee63bee82fd4af79bedaaab538f904341b35fbc1f6254b86166aa4ee24cf1` | `a5c79243ff7efc5a2867b32bbe98b72bf652f57fb17cd5bfa935a9abdd6842c8` |
| `LICENSE-protomaps` | `74f975cfedd168098c43b5cfd6e587e40604684c4ffcec3e90d24b3b09c061b0` | same |
| `LICENSE-tangrams-icons` | `46d0ca73c10d7366ef7bf3932d8508267096393ccc9ef3a41d1b1d1fe37023f1` | same |
| `LICENSE-noto-fonts` | `7713cfc8e3c36d5ec4aa3d6cffe7500a1b3310f8a86d914b8ea09c2a9dee7c2d` | same |
| `protomaps-sprites/light.json`, `dark.json` | `bfac76cf7ed5c2aa2992695904056a1c6b07785b7fd20e6c640cb44fd6244a2e` | same |
| `protomaps-sprites/light@2x.json`, `dark@2x.json` | `1fb5b123fbe35d2e1f6ac171513ce01df89e671273a417ee89c44886a4c132f0` | same |
| `protomaps-sprites/light.png` | `b6a34640917bdc57d0bd080836db33376371a3312ebe7b849045268015de3481` | same |
| `protomaps-sprites/light@2x.png` | `23f6e9df27c2e9a14385763980a24e3608966bfc8192a106058bc2ca959ab563` | same |
| `protomaps-sprites/dark.png` | `8920f68e8f9f7a4188da43e62a81bbc426532579fff7b5f27aad09e130f4246e` | same |
| `protomaps-sprites/dark@2x.png` | `6e01b4e366d304f27bbd55390511a3d4e39aa1d03eb3e82f873f7ea32e74cbe4` | same |

The glyph files, unchanged (`cd protomaps-fonts && sha256sum */*.pbf`):

```
43edfca91c285ba1226f09d5e74d68e1473a088c517f02a5212ff6ccb10037dc  Noto Sans Italic/0-255.pbf
8ee910ecd75aaabbe93e4afc42622e264492e39f47f7e4d906e6329fcdbb198e  Noto Sans Italic/12288-12543.pbf
a6f9f6574c86a4a28aba630ca1017857ceadd2370ed32a1293c35f819ab9bd60  Noto Sans Italic/256-511.pbf
5849298255f12639422a8b8ef32927b1ac49d59f725afaa6cbaf51550a5752fe  Noto Sans Italic/512-767.pbf
7d23ed8dd29eddca37ef7f78d2fce9af3181b1a421d8a93eac2534e112d7331d  Noto Sans Italic/65280-65535.pbf
5dc4e6680116fef01be024e272859d130262613c7e634409a590e5d50ad124ae  Noto Sans Italic/8192-8447.pbf
ba2f0118dd024e3041b158e5f9eb49bc0a658019f53f458e9f5c0b8efcd79b91  Noto Sans Medium/0-255.pbf
19287a6c02b7805a08bd562227e52a8bfe3f7bcea65cecb2e54844ae464b4d8f  Noto Sans Medium/12288-12543.pbf
d5e801a1a5b1d409d3298c3a1e1ca76328e2314a751078833a618620e8e66e4d  Noto Sans Medium/256-511.pbf
985e56060887a8e774fdf62ec4619f26bd44d264fcb837d315023f87d768f8e2  Noto Sans Medium/512-767.pbf
b97ca992c30adc2da836963c3ee7df4ac4492e794f277fb5fa1ed6ce4afdf3da  Noto Sans Medium/65280-65535.pbf
cc38e4956207f0edba1aaf749b61e8f6f1678ef1ad443d32ee285b21d0eb67aa  Noto Sans Medium/8192-8447.pbf
62c6d49b15fa836eb6aa45e259c7ca6762f44b011b09e47776efbe4a6db1b397  Noto Sans Regular/0-255.pbf
4d776ca89b51ab5ec679eda50ced7bbb12ccdf7b861d12daec7cfbe3f50445e8  Noto Sans Regular/12288-12543.pbf
2eca7561f9f566bcacfda5dd04fb5880baec1328ec0f5484678289a13994de8a  Noto Sans Regular/256-511.pbf
6abc80badad0e823e228ab739515be257c8b33bc68bb077dd873030e9b2d143a  Noto Sans Regular/512-767.pbf
953b22dad634ed0eb0a4c80aeb8ee9f88a7f10d80a75fdc6e9265403f34d52a3  Noto Sans Regular/65280-65535.pbf
8ea977a587352fe31b4159ffdbc9a40be79056f2472017c742ea1e4a931864b9  Noto Sans Regular/8192-8447.pbf
```

Local changes, so the files load as plain ES modules without an import map (an
inline `<script type="importmap">` would need a CSP hash):

* `hooks.module.js`: `from"preact"` → `from"./preact.module.js"`.
* `preact.module.js`, `hooks.module.js`, `maplibre-gl.mjs`, `maplibre-gl-worker.mjs`, `protomaps-basemaps.mjs`: the
  trailing `//# sourceMappingURL=` comment is removed (the maps are not vendored).

Upgrading: download the same paths at the new version, reapply the two edits, update
this table. `TestUIModulesHaveNoBareImports` fails if a bare specifier is left.
