# Page vocabulary (normative)

The canonical source of a knowledge page (DESIGN §33) is an HTML fragment that uses
only what is listed here. The page checker (`kb.PageChecker`, DESIGN §33.12) checks
every save against this document and the page type; the reader view (`kb.ReaderView`)
turns a checked page into the light text that models read. When this document and the
checker disagree, the checker is wrong and is fixed.

No inline `style`, no event attributes, no `class` except the values named below, no
scripts outside widgets, no comments, no free URLs (the only URLs are `cite` references
of kind `web`, `issue`, `pr` and `paper`, see "References").

## Page and sections

| element | attributes | rule | reader view |
|---|---|---|---|
| `article` | `data-type` = a page type (§ "Page types"); `data-item` = the id of the item the page describes (optional); `data-basis` = the page's default label (optional, see "Basis of statements") | exactly one, the whole page | `# title {#page}` and a line `種類 \| 項目 \| properties` |
| `header` | | first child: `h1`, then at most one `dl` of properties | (in the first two lines) |
| `dl` in `header` | | `dt` from the page type's property list (`章` for the lecture types); values are free text; creation and review state are provenance, not page text | `章: 12` |
| `section` | `id` (required, `[a-z][a-z0-9-]*`, unique in the page); `data-role` (required, list below); `data-item` (optional, space-separated item ids it describes); the basis attributes (optional, see "Basis of statements") | first child is its heading; nests one level (nested sections are `part` or `example`) | `## heading {#id role=… item=…}` |
| `h1` `h2` `h3` | | `h1` in the header, `h2` opens a top-level section, `h3` a nested one; nowhere else | (the `#` lines) |

Roles and their fixed headings (short nouns, 体言止め; the checker requires exactly these):

| role | heading | | role | heading |
|---|---|---|---|---|
| `summary` | 概要 | | `subjects` | 対象 |
| `checkpoints` | 要点 | | `axes` | 比較の軸 |
| `definition` | 定義 | | `choosing` | 使い分け |
| `why` | 背景 | | `goal` | 目的 |
| `mechanism` | 仕組み | | `steps` | 手順 |
| `example` | 例 | | `trace` | 実行例 |
| `pitfalls` | 注意点 | | `exceptions` | 例外 |
| `sources` | 出典 | | (generated) | 関連 |

A page type may add roles with their fixed headings (a project type adds, for
example, `requirements` 要件, `design` 設計案, `risks` リスク, `milestones`
マイルストーン, `references` 参照); the fixed heading of a role is defined once, in the
type file that introduces it, and is a short noun.

`part` is a sub-topic; its heading is written by the author, a short noun phrase
(体言止め) that names the section, since headings are read as the page's outline. Step
sections are numbered by the renderer, so their headings are bare nouns (発行,
ディスパッチ, 結果書き込み). `summary` is one `p` of 1 to 2 sentences, so it stays a
summary; `checkpoints` (要点) is one `ul` of 3 to 6 points, enough to carry the topic and
few enough to remember. Outside these counts the checker warns and the page still saves.

### 要点 (role `checkpoints`)

**Rule:** reading only the 要点 gives the minimum real understanding of the topic.
Each point is a complete statement that contains the fact itself (with its reason or
number where that is the substance), in one or two sentences, understandable without
the body. The points are ordered so that each builds on the ones before. The body then
expands, justifies and exemplifies them.

| | 要点 |
|---|---|
| bad (a topic in disguise) | TLB がデータキャッシュよりはるかに小さくて済む 3 つの理由． |
| good (the content itself) | TLB はデータキャッシュよりはるかに小さくて済む．1 エントリは変換だけの数バイトで，1 エントリが 1 ページ全体を覆い，ページテーブルが何段でも最終結果だけを保持するからである． |

**Checker heuristic (a warning, not the rule):** it flags a point that
- ends in こと, 理由, 方法, 違い, か or とは;
- ends without a predicate (its last character is not hiragana, so it is a bare noun phrase); or
- announces a count without the content (「3 つの理由」「2 つの方法」).

A point can pass the heuristic and still break the rule (a vague statement), or,
rarely, state content and still be flagged; the rule above is what a reviewer checks.

In the reader view the 要点 are numbered (`1.`, `2.`, …) because they build on each
other. They are the best short summary of a page for a model: a search result or a map
listing quotes the first point on its own (`kb_pages.lead`), so the first point must
stand alone.

**想起モード (recall mode)** in the renderer hides the 要点 too, since they are the
answers. It shows the title, the page's position on its map(s) and the section
headings. A first tap opens 要点, a second opens the body, and a tap on any heading
opens just that section.

**Why `section` + `data-role` + `id`:** the id is what a map node links to, what an
editing model quotes back with its version, and what marks and provenance are keyed
by; the role lets the checker enforce the skeleton and lets the renderer style the
fixed blocks without classes. `data-item` on the article and on sections is how item
links are derived (`kb_item_links`): the page says which item it describes, the map
does not.

### Page types

A page type is a TOML file, one per type, embedded in the binary: its name, its
Japanese name, the header properties it allows, the roles it adds with their fixed
headings, and its skeleton. New types (for example the project types) need no Go
change. The three lecture types:

Order is enforced; `?` optional, `*` any number; `part` sections may appear anywhere in
the body (after the checkpoints) or nested.

| type | sections in order |
|---|---|
| concept | summary, checkpoints, definition, why?, mechanism\*, example\*, pitfalls?, sources |
| comparison | summary, checkpoints, subjects (with one `part` per subject), axes (a table on shared axes), example\*, choosing, pitfalls?, sources |
| procedure | summary, checkpoints, goal, steps (one `part` per step), trace\*, exceptions?, pitfalls?, sources |

The 関連 block (parents, siblings with their group kind, children, cross-links) is
**not** written in the page; the renderer and the reader view generate it from the
maps. An item can be placed on several maps: the relations are listed per map, and
those identical on every map once, under 共通. Provenance (who created, edited,
reviewed, read or discussed a page or a section, and in which session) is also not in
the page; it is server data (DESIGN §33.8).

## Block elements

| element | attributes | rule | reader view |
|---|---|---|---|
| `p` | `data-desc` only inside `figure` | inline content | paragraph |
| `ul` `ol` `li` | | `li` may hold a nested list | `- ` / `1. ` lines, nested lists indented |
| `dl` `dt` `dd` | | term and definition pairs | `- **term**: definition` |
| `pre` > `code` | `code`: `data-lang` (optional, see "Code blocks") | exactly one `code`, plain text | fenced block, with the language when given |
| `table` `caption` `thead` `tbody` `tr` `th` `td` | `th`: `scope` = `col` \| `row` (required) | every row has the same number of cells; no `colspan`/`rowspan` | `表: caption` + Markdown table |
| `aside` | `data-kind` = `caution` \| `tip` \| `note` | callout of `p`/`ul`/`ol` | `> 注意: …` / `> ヒント: …` / `> メモ: …` |
| `div class="math"` | | display math, TeX source as text content | `$$ TeX $$` |
| `figure` | `id` (optional) | exactly one medium: inline `svg`, image `img`, widget `template`, diagram `pre data-diagram`, or record or page list `div`; then `figcaption` (required); then `p data-desc` (required except for records) | `[図: caption] description`, `[画像: caption] description` + a line `（代替テキスト: alt／添付: NAME）`, `[対話図: caption] description`, `[図(draw.io): caption] description` + the XML in a fenced block, `[データ: caption]` + its rows as a Markdown table |
| `img` | `src` = `attachment:NAME` (required); `alt` (required, at most 1000 bytes); `width`, `height` (optional, whole pixels 1 to 9999) | only as the medium of a `figure`; see "Images" | (in the figure line) |
| `template data-widget` | `data-height` (initial px) | free HTML, CSS and JS; never runs in the page | replaced by caption and description |
| `div data-record` | `data-record` = a record id, or `type:NAME[@FROM..TO][?query]` (see "Record tables") | placeholder for a live view of records (DESIGN §29) | the records' rows as a table, subject to the access rules |
| `div data-pages` | `data-pages` = `FOLDER[?query]` (see "Page lists") | placeholder for a live list of pages with their header properties | `[ページ一覧: caption]` + the pages as a table, subject to the access rules |

**Why no spans in tables:** a table must become a Markdown table in the reader view
and must stay readable on a phone; both break with merged cells. Split the table or use
a `dl` instead.

**Why the figure description is required:** the reader view and screen readers see
only text; a figure whose meaning is not in the text does not exist for them. The
renderer shows it behind 図の説明, and puts it in the SVG `<desc>`.

**Why widgets are `template` + sandboxed `iframe`:** a `template` is inert in the page
(its scripts never run there and the checker can skip its content); the renderer copies
it into `<iframe sandbox="allow-scripts" srcdoc="…">` (opaque origin, no access to the
page, storage or cookies) with a Content-Security-Policy meta tag (`default-src
'none'`, `connect-src 'none'`, inline script and style only), so a widget cannot reach
the network. The theme colours arrive as CSS variables `--bg --ink --soft --line
--accent --accent-ink --tint --warn --font`, and the widget reports its height by
`postMessage`.

## Record tables

`type:NAME` shows the latest 50 records of a type, `type:NAME@2026-11-01..2026-11-30`
those of a date range. A query after `?` makes the embed a live table that the page
view sorts and filters:

```html
<figure><div data-record="type:issue?status=active,waiting&amp;sort=-updated&amp;cols=number,title,status,blocker"></div>
<figcaption>Open issues</figcaption></figure>
```

| key | value |
|---|---|
| `project` | a project page id, or `*` for every project; without it a project-scoped type (such as `issue`) shows the records of the page's own project (DESIGN §38.1), any other type every record |
| `sort` | a top-level field key or `date`, `-` first for descending; default newest first |
| `cols` | field keys separated by commas (and `date`); default the type's columns |
| `limit` | 1 to 500 rows; default 200 |
| `view` | `table` (default) or `map`: the page view pins the rows on a map by their number fields `lat`,`lon` or `start_lat`,`start_lon` (to `end_lat`,`end_lon`), with the table one tap away; the reader view shows the table |
| `KEY=v1,v2` | keeps records whose field `KEY` is one of the values (a list field: any element) |
| `KEY!=v1,v2` | keeps the others |

Parts are joined with `&` (written `&amp;` in the HTML source); values have no spaces,
quotes, commas or `& = < >`. The reader view shows at most 30 rows and the count of the
rest, with the `record_query` call that reads them. The table is cached with the page for
offline reading. `type:issue` reads the work items of kind issue (the type `work`, DESIGN §39.2).

## Page lists

A page list shows the pages of a folder with their header properties, so a project page
can show its children's 状態 without a table written by hand (DESIGN §41.6):

```html
<figure><div data-pages=".?type=project&amp;sort=status&amp;cols=title,status,period,updated"></div>
<figcaption>Sub-projects</figcaption></figure>
```

`FOLDER` is `.` (or empty) for the page's own folder, `./SUB` for one below it, or a
folder path. The page itself is never listed.

| key | value |
|---|---|
| `type` | page types separated by commas; default every type |
| `sort` | `title`, `type`, `status` (状態), `period` (期間), `date` (日付), `updated` or `folder`, `-` first for descending; default path order |
| `cols` | the same keys separated by commas; default `title,type,status,updated` |
| `recursive` | `1` adds the pages of sub-folders |
| `limit` | 1 to 500 rows; default 200 |
| `view` | `table` (default) or `map`: the page view pins the rows on a map by their number fields `lat`,`lon` or `start_lat`,`start_lon` (to `end_lat`,`end_lon`), with the table one tap away; the reader view shows the table |

Property values are free text and sort as text, empty last. The page view sorts by a
header click; the reader view shows at most 30 rows and the count, leaves out pages a
model may not read and shows only the title of an `ask` page. The list is cached with the
page for offline reading.

## Basis of statements

Each section can say what its statements rest on. `data-basis` is one of `settled`
(textbook knowledge, a definition, a spec), `observed` (measured or seen in a given
setting) or `hypothesis` (believed, not checked). A nested section inherits its
parent's label, a section without one the article's `data-basis`, then the default of
the nearest folder (a setting, e.g. textbook folders settled, project folders observed).

An `observed` section may carry the facts of the observation:

| attribute | value |
|---|---|
| `data-observed` | the date of the observation, `YYYY-MM-DD`; without it the date the section was last written |
| `data-commit` | the commit or version it was observed at |
| `data-env` | the environment, one line (a machine, a board, a build) |
| `data-depends` | space-separated paths, components or versions it depends on |

```html
<section id="rounding" data-role="part" data-basis="observed" data-observed="2026-11-20"
  data-commit="9f3c2e1" data-env="P300" data-depends="tt_llk/sfpu_add.h"><h2>丸めの規則</h2>…</section>
```

What the system knows itself is not page text: which session wrote the section and
when (provenance), its re-verifications (`page_write op=verify`, with the date and the session),
and its corrections (`page_write op=correct`: what was believed, what replaced it, the evidence,
the date and the session). A correction keeps the history and flags every section of
another page that links to the corrected one (`page:ID#section`) for review. The reader
view tags each section:

```
## 丸めの規則 {#rounding role=part v=3} [observed 2026-11-20 9f3c2e1 P300; re-verified 2026-11-28; depends tt_llk/sfpu_add.h] [corrected 2026-11-20: was "add/sub truncate"]
## リングの同期 {#sync v=2} [observed 2026-11-28 e52c910 qb2] [basis changed: cites ring-hang#cause, corrected 2026-12-03 (was "…")]
## Blackhole との違い {#bh v=1} [hypothesis]
```

## Inline elements

| element | attributes | reader view |
|---|---|---|
| `strong` | | `**text**` |
| `em` | | `*text*` |
| `code` | | `` `text` `` |
| `a` | `href` = `item:ID` \| `page:ID` \| `page:ID#section` \| `#section` \| `attachment:NAME` \| `attachment:NAME#page=N` \| `record:N` (a record of the user's, such as a person in a meeting's header) | `[text](item:ID)` (the reference as written) |
| `span class="math"` | | `$TeX$` |
| `cite` | `data-kind`, `data-ref` (see "References"); only inside a `li` of the `sources` section | `[kind: ref] text` |

**Why `item:` links:** a page points at a *topic*, not at a file; the renderer resolves
`item:vm-tlb` through the item links to the page or section that describes it today,
or to the map position with a 未作成 mark. Links survive pages being split or moved,
and the checker can verify every target. `page:ID` uses the page's id, never its path,
so moving a page in the folder tree breaks nothing.

**Why math is TeX as text content (`<span class="math">\log_2 N</span>`) and not a
`data-tex` attribute:** one copy of the source, visible as a fallback without the
renderer, readable and editable as plain text (by people and by the model), and kept
verbatim in the reader view. Only `<` and `&` need escaping (`&amp;` for TeX's `\&`).

## References and attachments

The `sources` (出典) section is a `ul`; each `li` holds free text and at most one
`cite`. A `cite` is a typed external reference; the checker validates `data-ref` by
kind, and every reference is indexed (`kb_refs`) so that one can go from a session, an
issue or a paper to the pages that cite it.

| `data-kind` | `data-ref` | example |
|---|---|---|
| `issue` | `owner/repo#N` (GitHub) or an `https://` URL | `<cite data-kind="issue" data-ref="kinginu/mado#12">The relay drops frames</cite>` |
| `pr` | `owner/repo#N` (GitHub) or an `https://` URL | `<cite data-kind="pr" data-ref="kinginu/mado#15">Fix the relay</cite>` |
| `paper` | `doi:…`, `arxiv:NNNN.NNNNN` or an `https://` URL | `<cite data-kind="paper" data-ref="arxiv:1706.03762">Attention is all you need</cite>` |
| `book` | free text, optionally `isbn:…` | `<cite data-kind="book" data-ref="isbn:978-0128119051">Computer Architecture</cite>` |
| `web` | an `https://` URL | `<cite data-kind="web" data-ref="https://example.org/a">Article</cite>` |
| `session` | `session:ID`, a mado or Claude Code session | `<cite data-kind="session" data-ref="session:s-1102a">仮想記憶の章を取り込み</cite>` |

An **attachment** is a file stored with the page (a PDF of slides, a paper); the page
refers to it with `<a href="attachment:NAME">` (`#page=N` opens a PDF at a page), and
the checker requires that the attachment exists. The reader view writes
`[添付: NAME] text`; the content of attachments is never part of the reader view.

## Inline SVG (inside `figure`)

Elements `svg` (`viewBox` required; `role="img"` and `aria-hidden` allowed), `defs`, `g`,
`use`, `clipPath`, `rect`, `line`, `path`, `circle`, `text`, `tspan` with geometry,
stroke and transform attributes only. Colours come from a fixed class list so figures
follow the theme and the region hue: `box`, `box-accent`, `line`, `line-accent`, `txt`,
`txt-small`, `txt-strong`, `txt-mono`. There are no `fill` or `stroke` colour values and
no `style`; `symbol`, `image`, `a`, `foreignObject`, `style`, `script`, animation and
gradient elements are refused.

| element | attributes |
|---|---|
| `svg` | `viewBox` (four numbers), `role="img"`, `aria-hidden="true"` |
| `g` | `class`, `transform`, `clip-path`, stroke attributes, `id` (in `defs`) |
| `rect` | `x y width height rx ry`, `class`, `transform`, `clip-path`, stroke attributes, `id` (in `defs`) |
| `line` | `x1 y1 x2 y2`, the same |
| `path` | `d` (path data: commands and numbers only), the same |
| `circle` | `cx cy r`, the same |
| `use` | `href` (required), `x y width height`, the same |
| `text` | `x y dx dy`, `text-anchor` = `start` \| `middle` \| `end`, `class`, `transform`, `clip-path`, `id` (in `defs`) |
| `tspan` | `x y dx dy`, `class` |
| `defs` | none; directly in the `svg` |
| `clipPath` | `id` (required), `transform`, `clipPathUnits` = `userSpaceOnUse` \| `objectBoundingBox`; only in `defs`; holds `path`, `rect`, `circle` |

Geometry values are numbers (`[-+]?` digits with an optional fraction and exponent, an
optional `px` or `%`). Every other value has its own grammar, below; a value is never
accepted because it "looks harmless". The canonical form keeps numbers and attributes as
written, in source order, so re-saving a figure never changes its bytes or its section
hash; the importers write numbers with at most two decimals.

### Stroke attributes

On `g`, `rect`, `line`, `path`, `circle` and `use`:

| attribute | grammar |
|---|---|
| `stroke-width` | an unsigned number, optional `px`, from 0 to 100 |
| `stroke-dasharray` | `none`, or 1 to 16 unsigned numbers from 0 to 1000 separated by commas or spaces, whose sum is at least 0.1 |
| `stroke-dashoffset` | a number from −10000 to 10000 |
| `stroke-linecap` | `butt` \| `round` \| `square` |
| `stroke-linejoin` | `miter` \| `round` \| `bevel` |
| `stroke-miterlimit` | an unsigned number from 1 to 100 |

An unsigned number here is `\d{1,7}(\.\d{1,8})?` or `\.\d{1,8}`: no sign, no exponent.
The theme classes `line` and `line-accent` give a stroke width only where neither the
element nor an ancestor sets `stroke-width`.

```html
<path d="M0 0L40 0" class="line" stroke-width="0.4" stroke-dasharray="3 2" stroke-linecap="round"/>
```

### Transforms

`transform` on `g`, `rect`, `line`, `path`, `circle`, `text`, `use` and `clipPath` is a
list of 1 to 16 functions, separated by spaces or one comma, at most 512 bytes:

```
transform-list := function ( [ws] [","] [ws] function )*
function       := "matrix(" n n n n n n ")" | "translate(" n [n] ")" | "scale(" n [n] ")"
                | "rotate(" n [n n] ")" | "skewX(" n ")" | "skewY(" n ")"
n              := [+-]? digits ( "." digits )? ( [eE] [+-]? 1-2 digits )?   (|n| ≤ 10^7)
```

Arguments are separated by spaces or one comma. `translate(1,2) rotate(45 10 10)` passes;
`translate()`, `translate(1,,2)`, `rotate(1e99)` and anything with other characters do not.

### Reuse: `defs` and `use`

A figure may define shapes once and draw them many times (TeX glyphs, repeated boxes):

- `defs` sits directly in the `svg`. Each of its children carries an `id`
  (`[A-Za-z][A-Za-z0-9_-]*`, at most 64 characters); no other element in a figure
  carries an `id`. Ids are unique within their figure.
- `use` draws one child of `defs` of the **same figure**: `href` is exactly `#id`. URLs
  of any form (absolute, relative, protocol-relative, `data:`, another document's
  fragment), an empty `href` and `xlink:href` are refused; `use` cannot name a
  `clipPath`, its own ancestor, or start a cycle through other `use` elements.
- Bounds, so a small `defs` cannot become a rendering bomb: `use` nests at most 4 levels
  (a `use` inside a `defs` entry that another `use` draws); a figure has at most 8000
  `use` elements and its `use` elements draw at most 60 000 elements in total (each
  counted with what it nests); a page has at most 30 000 `use` elements and 250 000 drawn
  elements.
- `clipPath` lives in `defs`; `clip-path="url(#id)"` names a `clipPath` of the same
  figure, and nothing inside a `clipPath` is clipped.

**Ids are scoped to their figure.** Two figures of a page may use the same ids (two TeX
figures both have a glyph `g0-1`); the checker resolves every `href` and `clip-path`
inside its own `svg`. The renderer rewrites each id to a prefix unique to the rendered
page and the figure (`kbg<n>f<k>-` + id) and rewrites `href` and `clip-path` the same
way, so a reference can never resolve into another figure, another page on screen, or
the app.

```html
<svg viewBox="0 0 120 40" role="img">
  <defs><path id="g0-65" d="M0 0L4 -9L8 0Z"/></defs>
  <use href="#g0-65" x="10" y="20" class="txt"/><use href="#g0-65" x="20" y="20" class="txt"/>
</svg>
```

## Images

A raster image is a figure medium like an inline SVG: `<img src="attachment:NAME"
alt="…">`, where NAME is an attachment of the same page. Nothing else is a source: no
`http(s):`, no `data:`, no other scheme, no path, no `#page=`. The checker requires that
the attachment exists and that its stored type is PNG, JPEG, WebP, GIF or AVIF; an SVG or
PDF attachment is not an image here. `alt` says in a few words what the image shows; the
caption and the description are required as for every figure. `width` and `height` are
the display size in CSS pixels (optional; the renderer never draws the image wider than
the column).

```html
<figure id="fig-board">
  <img src="attachment:board.png" alt="評価ボードの写真" width="1200" height="800">
  <figcaption>評価ボード</figcaption>
  <p data-desc>中央に SoC，右に DRAM が 2 枚ある．</p>
</figure>
```

Reader view: `[画像: 評価ボード] {#fig-board} 中央に SoC，右に DRAM が 2 枚ある．` and a line
`（代替テキスト: 評価ボードの写真／添付: board.png）`. The image's bytes are never part of the
reader view. Deleting an attachment that a figure shows is refused like one that a link
names.

## Code blocks

`<pre><code data-lang="c++">…</code></pre>`: `data-lang` is optional, only on the `code`
of a `pre`, and matches `[A-Za-z0-9][A-Za-z0-9+#-]{0,23}` (`c`, `c++`, `go`, `python`,
`x86asm`, `ptx`, `bash`, `c#`). The renderer shows it as a small label and, for a few
languages (C, C++, Go, Python, JavaScript, shell, x86 assembly, PTX), colours comments,
strings, numbers and keywords; the code itself stays plain text. The reader view writes a
fenced block with the language (`` ```c++ ``), using a longer fence when the code holds
three backticks.

## Diagrams (draw.io)

A diagram that a person draws and edits in draw.io is a figure whose medium is the
diagram's XML as text: `<pre data-diagram="drawio"><code>…</code></pre>`. The text is one
uncompressed `<mxGraphModel>` element (what draw.io calls the XML of one page, not the
`<mxfile>` wrapper and not the compressed form), HTML-escaped like any text (`&lt;`,
`&amp;`; a label's own markup inside a `value` attribute is therefore escaped twice). The
caption and the description are required as for every figure.

```html
<figure id="fig-walk">
  <pre data-diagram="drawio"><code>&lt;mxGraphModel&gt;&lt;root&gt;&lt;mxCell id="0"/&gt;&lt;mxCell id="1" parent="0"/&gt;
&lt;mxCell id="tlb" value="TLB" style="rounded=1;whiteSpace=wrap;html=1;" vertex="1" parent="1"&gt;&lt;mxGeometry x="40" y="40" width="120" height="60" as="geometry"/&gt;&lt;/mxCell&gt;
&lt;/root&gt;&lt;/mxGraphModel&gt;</code></pre>
  <figcaption>アドレス変換の流れ</figcaption>
  <p data-desc>仮想アドレスはまず TLB を引く．</p>
</figure>
```

**Why the XML is the source and not a picture:** the person edits the same XML in the
page (the 編集 button opens draw.io on it and saves with the section's version), and a
model reads and patches it as text: the reader view gives it in a fenced `xml` block
after `[図(draw.io): caption] description`, unescaped. To change a diagram, replace its
section with the edited XML escaped again; cell ids that stay the same keep the history
readable. Choose an inline SVG instead for a small figure that should follow the theme
colours and that nobody will edit by hand.

## Per-user state: 既読 and 理解 (not in the page source)

Marks are kept per user outside the page source (DESIGN §33.7):

| mark | unit | set when | values |
|---|---|---|---|
| 既読 (read) | one section of one page, at one section version | by reading: automatically when the section has been read through, or by hand per section or for the whole page. A direct edit or review by the person counts as read | 未読 / 既読; a section changed after it was read is 未読 again (更新あり) |
| 理解 (understanding) | one item, the same on every map and page | only when recalling: in 想起モード (「説明できた？」), in the map's side view, or with the control by the page title or a section that a map node points to. Never by reading | 未評価 / 知らない / 曖昧 / 知っている, with the date |

Reading positions (page, section, offset) and bookmarks (page, section) are kept the
same way. The latest write per key wins by the client's timestamp. The page source is
never changed by a mark, and the reader view does not include them.
