// Checks of the explorer's tree model (tree_model.js). Run in a browser by importing this
// module from the hub's /ui/<version>/kb/ path and calling run() → [{name, ok, detail}].
import { buildTree, visibleRows, keyMove, findFolder, pagesUnder, ancestors } from "./tree_model.js";

const FOLDERS = [
  { path: "Knowledge", parent: "" }, { path: "Knowledge/Hardware", parent: "Knowledge" },
  { path: "Knowledge/Computer Architecture", parent: "Knowledge" }, { path: "Projects", parent: "" },
  { path: "Projects/flash-comm", parent: "Projects" }, { path: "Inbox", parent: "" },
];
const PAGES = [
  { id: "tlb", path: "Knowledge/Computer Architecture/TLB", title: "TLB", type: "concept" },
  { id: "rob", path: "Knowledge/Computer Architecture/Reorder buffer", title: "Reorder buffer", type: "concept" },
  { id: "bar", path: "Knowledge/Hardware/PCIe BAR", title: "PCIe BAR mapping", type: "procedure" },
  { id: "fc", path: "Projects/flash-comm/flash-comm", title: "flash-comm", type: "project" },
  { id: "loose", path: "Loose page", title: "Loose page", type: "note" },
];
const UNREAD = { tlb: { unread: 3 }, rob: { unread: 1 }, fc: { unread: 2 } };

export function run() {
  /** @type {{name: string, ok: boolean, detail?: string}[]} */
  const out = [];
  const check = (/** @type {string} */ name, /** @type {boolean} */ ok, detail = "") => out.push({ name, ok, detail });
  const root = buildTree(FOLDERS, PAGES, UNREAD);
  check("root pages", root.pages.length === 1 && root.pages[0].id === "loose");
  check("totals", root.total === 5 && (findFolder(root, "Knowledge") || { total: 0 }).total === 3);
  check("unread sums upwards", (findFolder(root, "Knowledge") || { unread: 0 }).unread === 4 && root.unread === 6);
  check("pagesUnder", pagesUnder(/** @type {any} */ (findFolder(root, "Knowledge"))).map((p) => p.id).join() === "bar,tlb,rob");
  check("ancestors", ancestors("a/b/c").join("|") === "a|a/b");

  let rows = visibleRows(root, new Set(), "", UNREAD);
  check("closed: top folders and loose pages", rows.map((r) => r.key).join() === "f:Knowledge,f:Projects,f:Inbox,p:loose", rows.map((r) => r.key).join());
  rows = visibleRows(root, new Set(["Knowledge", "Knowledge/Computer Architecture"]), "", UNREAD);
  const arch = rows.find((r) => r.key === "f:Knowledge/Computer Architecture");
  check("open: depth and count", !!arch && arch.depth === 1 && arch.count === 2 && arch.unread === 4);
  check("open: pages after subfolders", rows.findIndex((r) => r.key === "p:tlb") > rows.findIndex((r) => r.key === "f:Knowledge/Hardware"));

  // A filter opens what matches; a folder name hit shows its pages whole.
  rows = visibleRows(root, new Set(), "tlb", UNREAD);
  check("filter on a title", rows.map((r) => r.key).join() === "f:Knowledge,f:Knowledge/Computer Architecture,p:tlb", rows.map((r) => r.key).join());
  rows = visibleRows(root, new Set(), "hardware", UNREAD);
  check("filter on a folder name", rows.map((r) => r.key).join() === "f:Knowledge,f:Knowledge/Hardware,p:bar", rows.map((r) => r.key).join());
  rows = visibleRows(root, new Set(), "zzz", UNREAD);
  check("filter without a match", rows.length === 0);

  // Keyboard moves.
  rows = visibleRows(root, new Set(["Knowledge"]), "", UNREAD);
  let m = keyMove(rows, "f:Knowledge", "ArrowDown");
  check("down", m.cursor === "f:Knowledge/Hardware");
  m = keyMove(rows, "f:Knowledge/Hardware", "ArrowRight");
  check("right opens a closed folder", m.open === "Knowledge/Hardware" && m.cursor === "f:Knowledge/Hardware");
  m = keyMove(rows, "f:Knowledge", "ArrowRight");
  check("right on an open folder steps in", m.cursor === "f:Knowledge/Hardware");
  m = keyMove(rows, "f:Knowledge/Hardware", "ArrowLeft");
  check("left on a closed folder goes to the parent", m.cursor === "f:Knowledge");
  m = keyMove(rows, "f:Knowledge", "ArrowLeft");
  check("left on an open folder closes it", m.close === "Knowledge");
  m = keyMove(rows, "f:Knowledge", "ArrowUp");
  check("up at the top", m.top === true);
  m = keyMove(rows, "p:loose", "Enter");
  check("enter activates", !!m.activate && m.activate.id === "loose");
  return out;
}
