// Checks of the explorer's tree model (tree_model.js). Run in a browser by importing this
// module from the hub's /ui/<version>/kb/ path and calling run() → [{name, ok, detail}].
import { buildTree, visibleRows, keyMove, findFolder, pagesUnder, ancestors, viewNodes, projectFolders, orderTop, indexPage, listRows, sortRows, shownCols } from "./tree_model.js";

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
  const root = buildTree(FOLDERS, PAGES, UNREAD, [], []);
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

  // view nodes (DESIGN §41.3)
  check("project folder", projectFolders(PAGES).fc === "Projects/flash-comm");
  const mounts = [{ view: "people", path: "People" }, { view: "inbox", path: "Inbox" }, { view: "maps", path: "Maps" }];
  const nv = viewNodes({ pages: PAGES, sessions: [{ id: "s1", home: "Knowledge/Hardware" }, { id: "s2", home: "" }],
    maps: [{ id: "m1", folder: "Knowledge" }, { id: "m2", folder: "" }], mounts, feats: { inbox: false, records: true } });
  const names = (/** @type {string} */ p) => (nv.views.get(p) || []).map((v) => v.view + (v.id ? ":" + v.id : "")).join();
  check("root has all sessions", names("") === "sessions");
  check("project: work and sessions", names("Projects/flash-comm") === "work:fc,sessions");
  check("a folder with sessions", names("Knowledge/Hardware") === "sessions");
  check("a map in its folder, one without under Maps", names("Knowledge") === "map:m1" && names("Maps") === "map:m2");
  check("inbox without the inbox feature", names("Inbox") === "work,unfiled", names("Inbox"));
  const t2 = buildTree(FOLDERS, PAGES, UNREAD, ["People", "Maps"], []);
  check("mount folders in name order", t2.folders.map((f) => f.name).join() === "Knowledge,Projects,Inbox,Maps,People" ||
    t2.folders.map((f) => f.name).join() === "Inbox,Knowledge,Maps,People,Projects", t2.folders.map((f) => f.name).join());
  rows = visibleRows(t2, new Set(["Projects", "Projects/flash-comm"]), "", UNREAD, nv.views, nv.mounts);
  check("view rows lead their folder", rows.some((r) => r.key === "v:Projects/flash-comm:work:fc") && rows[0].key === "v::sessions");
  check("mount mark", (rows.find((r) => r.key === "f:People") || {}).mount === "people");
  check("filter hides view rows", !visibleRows(t2, new Set(), "tlb", UNREAD, nv.views, nv.mounts).some((r) => r.kind === "v"));

  // the user's order of top-level folders; names that do not exist are skipped
  const order = ["Inbox", "Projects", "Nowhere", "Knowledge", "People"];
  const t3 = buildTree(FOLDERS, PAGES, UNREAD, ["People", "Maps"], order);
  check("ordered top level", t3.folders.map((f) => f.name).join() === "Inbox,Projects,Knowledge,People,Maps", t3.folders.map((f) => f.name).join());
  check("sub-folders keep their order", (findFolder(t3, "Knowledge") || { folders: [] }).folders.map((f) => f.name).join() === "Hardware,Computer Architecture");
  const paths = ["Knowledge", "Knowledge/Hardware", "Life", "Projects", "Projects/flash-comm", "Zeta"];
  check("orderTop on paths", orderTop(paths, ["Projects", "Knowledge"], (p) => p).join() === "Projects,Projects/flash-comm,Knowledge,Knowledge/Hardware,Life,Zeta",
    orderTop(paths, ["Projects", "Knowledge"], (p) => p).join());
  check("orderTop without an order", orderTop(paths, [], (p) => p).join() === paths.join());

  // folder listings: index pages, properties, sorting with empty cells last
  const LP = [
    { id: "a", path: "P/a/a", title: "a", type: "project", props: { "状態": "進行中" }, updated_at: 5 },
    { id: "b", path: "P/b/b", title: "b", type: "note", updated_at: 9 },
    { id: "n1", path: "P/n1", title: "n1", type: "project", props: { "状態": "完了", "期間": "2026-12" }, updated_at: 3 },
    { id: "n2", path: "P/n2", title: "n2", type: "note", updated_at: 7 },
    { id: "n3", path: "P/n3", title: "n3", type: "project", props: { "状態": "中断" }, updated_at: 1 },
  ];
  const lt = buildTree([], LP, { n2: { unread: 2 } }, [], []);
  const pf = /** @type {any} */ (findFolder(lt, "P"));
  check("index page", (indexPage(/** @type {any} */ (findFolder(lt, "P/a"))) || {}).id === "a" && (indexPage(/** @type {any} */ (findFolder(lt, "P/b"))) || {}).id === "b");
  const lr = listRows(pf, { n2: { unread: 2 } }, { a: 4 });
  check("folder rows", lr.folders.map((r) => r.title + ":" + ((r.props || {})["状態"] || "") + ":" + r.work + ":" + r.pages).join() === "a:進行中:4:1,b:::1",
    JSON.stringify(lr.folders));
  check("sort by status", sortRows(lr.pages, "status").map((r) => r.id).join() === "n3,n1,n2" && sortRows(lr.pages, "status", true).map((r) => r.id).join() === "n1,n3,n2");
  check("sort by updated", sortRows(lr.pages, "updated", true).map((r) => r.id).join() === "n2,n1,n3");
  check("shown columns", shownCols(lr.pages, ["title", "status", "period", "date", "unread"]).join() === "title,status,period,unread");
  return out;
}
