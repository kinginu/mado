#!/usr/bin/env python3
"""Convert the knowledge-map mock-ups into the kb fixtures (DESIGN §33.13).

Usage: python3 -I tools/kb-fixtures.py <mockups-dir> [<out-dir>]

Reads data.js, pages/map-os.js, pages/map-hues.json, pages/provenance.json and the
four sample pages; writes maps.json, pages.json, provenance.json and pages/*.html
under <out-dir> (default internal/kb/testdata). Run once; the output is committed.
"""
import json
import os
import re
import sys
from datetime import datetime, timedelta, timezone

JST = timezone(timedelta(hours=9))
STATUS = {"learned": "known", "partial": "vague", "unlearned": "unknown"}
PAGES = [  # id, path in the folder tree
    ("tlb", "講義/CS6290/仮想記憶/TLB"),
    ("address-fields", "講義/CS6290/キャッシュ/アドレスの分解"),
    ("tournament-vs-hierarchical", "講義/CS6290/分岐予測/トーナメントと階層型"),
    ("tomasulo", "講義/CS6290/命令レベル並列/Tomasulo"),
]


def split_args(body):
    out, depth, q, cur = [], 0, None, ""
    for c in body:
        if q:
            cur += c
            if c == "\\":
                continue
            if c == q:
                q = None
            continue
        if c in "\"'":
            q = c
        elif c in "([{":
            depth += 1
        elif c in ")]}":
            depth -= 1
        elif c == "," and depth == 0:
            out.append(cur.strip())
            cur = ""
            continue
        cur += c
    if cur.strip():
        out.append(cur.strip())
    return out


def lit(s):
    s = s.strip()
    if s in ("null", "undefined"):
        return None
    if s.startswith("["):
        return [lit(x) for x in split_args(s[1:-1])]
    if s.startswith('"'):
        return json.loads(s)
    if re.fullmatch(r"-?\d+", s):
        return int(s)
    return s  # an identifier such as L, P, U


def obj(s):
    """A JS object literal of plain keys and literal values."""
    out = {}
    for kv in split_args(s.strip()[1:-1]):
        k, v = kv.split(":", 1)
        out[k.strip()] = lit(v)
    return out


def calls(src):
    for m in re.finditer(r"(?<![\w.])(an|n)\(\s*(\"|\d)", src):
        if src[max(0, m.start() - 9):m.start()].endswith("function "):
            continue
        i, depth, q = m.end() - 1, 1, None
        while depth:
            c = src[i]
            if q:
                if c == "\\":
                    i += 1
                elif c == q:
                    q = None
            elif c in "\"'":
                q = c
            elif c == "(":
                depth += 1
            elif c == ")":
                depth -= 1
            i += 1
        yield m.group(1), split_args(src[m.end() - 1:i - 1])


def node(rest, consts):
    n = {"id": lit(rest[0]), "parent": lit(rest[1]), "ja": lit(rest[2]), "en": lit(rest[3]),
         "gloss_ja": lit(rest[4]), "gloss_en": lit(rest[5])}
    ch = lit(rest[6])
    n["chapter"] = ch if isinstance(ch, list) else [ch]
    n["status"] = consts[lit(rest[7])]
    n["extra"] = obj(rest[8]) if len(rest) > 8 else {}
    return n


def placement(n, session=0):
    e = n["extra"]
    p = {"item_id": n["id"], "parent": n["parent"] or "", "group": e.get("group", "plain")}
    for src, dst in (("axis_ja", "axis_ja"), ("axis_en", "axis_en"), ("shared_ja", "trait_ja"), ("shared_en", "trait_en")):
        if e.get(src):
            p[dst] = e[src]
    if e.get("expect"):
        p["expect"] = e["expect"]
    if session:
        p["session"] = session
    return p


def ms(t):
    return int(datetime.strptime(t, "%Y-%m-%d %H:%M").replace(tzinfo=JST).timestamp() * 1000)


def main():
    root = sys.argv[1]
    out = sys.argv[2] if len(sys.argv) > 2 else os.path.join(os.path.dirname(__file__), "..", "internal", "kb", "testdata")
    src = open(os.path.join(root, "data.js"), encoding="utf-8").read()
    consts = {"L": "learned", "P": "partial", "U": "unlearned"}
    base, adds = [], []
    for kind, args in calls(src):
        if kind == "an":
            after = None if args[1].strip() == "null" else ("<append>" if args[1].strip() == "undefined" else lit(args[1]))
            adds.append((int(args[0]), after, node(args[2:], consts)))
        else:
            base.append(node(args, consts))
    status = {n["id"]: n["status"] for n in base + [a[2] for a in adds]}
    for m in re.finditer(r"\{\s*id:\s*\"([^\"]+)\",\s*status:\s*([LPU])\s*\}", src):
        status[m.group(1)] = consts[m.group(2)]

    items, order = {}, {}
    for n in base:
        items[n["id"]] = n
        order.setdefault(n["parent"] or "", []).append(n["id"])
    sess = {}
    for s, after, n in sorted(adds, key=lambda a: a[0]):  # stable within a session
        items[n["id"]], sess[n["id"]] = n, s
        lst = order.setdefault(n["parent"], [])
        if after == "<append>":
            lst.append(n["id"])
        elif after is None:
            lst.insert(0, n["id"])
        else:
            lst.insert(lst.index(after) + 1, n["id"])

    def tree(order, nodes, sessions):
        res, stack = [], list(reversed(order.get("", [])))
        while stack:
            i = stack.pop()
            res.append(placement(nodes[i], sessions.get(i, 0)))
            stack.extend(reversed(order.get(i, [])))
        return res

    ca_links = [{"from": m.group(1), "to": m.group(2), "ja": m.group(3), "en": m.group(4)} for m in
                re.finditer(r'\{\s*from:\s*"([^"]+)",\s*to:\s*"([^"]+)",\s*ja:\s*"([^"]+)",\s*en:\s*"([^"]+)"', src)]

    osrc = open(os.path.join(root, "pages", "map-os.js"), encoding="utf-8").read()
    opl = json.loads(re.search(r"/\* BEGIN-JSON \*/(.*?)/\* END-JSON \*/", osrc, re.S).group(1))
    olinks = json.loads(re.search(r"/\* BEGIN-LINKS \*/(.*?)/\* END-LINKS \*/", osrc, re.S).group(1))
    os_nodes, os_order = {}, {}
    for p in opl:
        if not p.get("shared"):
            n = {k: p.get(k) for k in ("id", "parent", "ja", "en", "gloss_ja", "gloss_en", "chapter")}
            n["status"] = p["status"]
            items[p["id"]] = n
            status[p["id"]] = p["status"]
        extra = {k: p[k] for k in ("group", "expect", "axis_ja", "axis_en", "shared_ja", "shared_en") if k in p}
        os_nodes[p["id"]] = {"id": p["id"], "parent": p["parent"], "extra": extra}
        os_order.setdefault(p["parent"] or "", []).append(p["id"])

    hues = json.load(open(os.path.join(root, "pages", "map-hues.json"), encoding="utf-8"))["maps"]
    item_list = []
    for i in sorted(items):
        n = items[i]
        it = {"id": i, "ja": n["ja"], "en": n["en"], "gloss_ja": n.get("gloss_ja") or "", "gloss_en": n.get("gloss_en") or ""}
        if n.get("chapter"):
            it["meta"] = {"chapter": n["chapter"]}
        item_list.append(it)
    maps = {
        "items": item_list,
        "maps": [
            {"id": "ca", "title_ja": "コンピュータアーキテクチャ", "title_en": "Computer Architecture", "arrangement": "hybrid",
             "hues": hues["ca"]["hues"], "placements": tree(order, items, sess), "links": ca_links},
            {"id": "os", "title_ja": "OS のメモリ管理", "title_en": "OS memory management", "arrangement": "hybrid",
             "hues": hues["os"]["hues"], "placements": tree(os_order, os_nodes, {}),
             "links": [{"from": l["from"], "to": l["to"], "ja": l["ja"], "en": l["en"]} for l in olinks]},
        ],
        "understanding": [{"item_id": i, "level": STATUS[status[i]]} for i in sorted(status) if i in items],
    }
    os.makedirs(os.path.join(out, "pages"), exist_ok=True)
    with open(os.path.join(out, "maps.json"), "w", encoding="utf-8") as f:
        json.dump(maps, f, ensure_ascii=False, indent=1)
        f.write("\n")

    pages = []
    for pid, path in PAGES:
        html = open(os.path.join(root, "pages", pid + ".html"), encoding="utf-8").read()
        with open(os.path.join(out, "pages", pid + ".html"), "w", encoding="utf-8") as f:
            f.write(html)
        pages.append({"id": pid, "path": path, "file": "pages/" + pid + ".html"})
    with open(os.path.join(out, "pages.json"), "w", encoding="utf-8") as f:
        json.dump(pages, f, ensure_ascii=False, indent=1)
        f.write("\n")

    prov = json.load(open(os.path.join(root, "pages", "provenance.json"), encoding="utf-8"))
    sessions = []
    for sid, s in prov["sessions"].items():
        person = s["actor"] == "本人"
        sessions.append({"session_id": sid, "source": "editor" if person else "claude-code", "title": s["title"],
                         "actor_kind": "person" if person else "model", "model": "" if person else s["actor"],
                         "provider": "" if person else "anthropic", "started_at": ms(s["start"]), "ended_at": ms(s["end"])})
    events = []
    for pid, evs in prov["pages"].items():
        for e in evs:
            person = e["actor"] == "本人"
            kind = "reviewed" if e["kind"] == "reviewed-by-person" else e["kind"]
            events.append({"page_id": pid, "kind": kind, "actor_kind": "person" if person else "model",
                           "model": "" if person else e["actor"], "session_id": e["session"], "summary": e["summary"],
                           "sections": e["sections"], "at": ms(e["time"])})
    events.append({"map_id": "os", "kind": "created", "actor_kind": "model", "model": "Claude Opus", "session_id": "s-1120a",
                   "summary": "地図 os を作成", "sections": [], "at": ms("2026-11-20 15:30")})
    with open(os.path.join(out, "provenance.json"), "w", encoding="utf-8") as f:
        json.dump({"sessions": sessions, "events": events}, f, ensure_ascii=False, indent=1)
        f.write("\n")


if __name__ == "__main__":
    main()
