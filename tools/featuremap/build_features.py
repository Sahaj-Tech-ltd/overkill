#!/usr/bin/env python3
"""Build tools/featuremap/features.json from the hand-authored catalog.

The catalog (catalog.py) lists each feature with source quotes given as
(file, quote). This script resolves every quote to its 1-based line by
searching the file (HTML tags stripped, entities decoded, whitespace
collapsed), rejects quotes that are missing or longer than 20 words,
checks raw surface names against docs/featuremap/raw/surfaces.json, derives
seeds, sorts everything and writes byte-stable JSON. No timestamps.

    python tools/featuremap/surfaces.py
    python tools/featuremap/build_features.py
"""
import html
import json
import os
import re
import sys
sys.dont_write_bytecode = True

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))
sys.path.insert(0, HERE)
from catalog import FEATURES  # noqa: E402

TAG = re.compile(r"<[^>]+>")
WS = re.compile(r"\s+")
_cache = {}


def norm(s):
    return WS.sub(" ", html.unescape(TAG.sub(" ", s))).strip()


def file_lines(path):
    if path not in _cache:
        with open(os.path.join(ROOT, path), encoding="utf-8", errors="replace") as fh:
            _cache[path] = [norm(l) for l in fh.read().split("\n")]
    return _cache[path]


def resolve(path, quote, hint=None):
    q = norm(quote)
    ls = file_lines(path)
    hits = [i + 1 for i, l in enumerate(ls) if q in l]
    if not hits:
        return None
    if hint and hint in hits:
        return hint
    return hits[0]


SURF = json.load(open(os.path.join(ROOT, "docs", "featuremap", "raw", "surfaces.json"), encoding="utf-8"))
KNOWN = {}
for it in SURF["items"]:
    KNOWN.setdefault(it["kind"], set()).add(it["name"])
CLI_WORDS = {n.split()[0] for n in KNOWN.get("cli", ())}

SEED_PREFIXES = ("cli:", "tool:", "rpc:", "slash:", "preload:", "ui:", "cfg:", "ipc:", "event:", "gopkg:", "go:", "js:", "http:")


def check_surface(s):
    kind, _, name = s.partition(":")
    if kind == "cli":
        return all(w in CLI_WORDS for w in name.split()[1:]) and name.startswith("overkill")
    if kind == "ui":
        return name in KNOWN.get("ui", ()) or name in KNOWN.get("ui_element", ())
    if kind in ("tool", "rpc", "preload", "palette"):
        return name in KNOWN.get(kind, ())
    if kind == "slash":
        surface, _, cmd = name.partition(":")
        if surface == "tui":
            return ("tui:" + cmd.lstrip("/")) in KNOWN.get("slash", ())
        return name in KNOWN.get("slash", ())
    if kind == "ipc":
        return any(it.get("ipc") == name for it in SURF["items"] if it["kind"] == "preload") or name in KNOWN.get("ipc_event", ())
    if kind == "http":
        return name.split(" ", 1)[-1] in KNOWN.get("http", ()) or name in KNOWN.get("http", ())
    if kind == "cfg":
        return True
    return False


def seed_of(s):
    kind, _, name = s.partition(":")
    if kind == "slash":
        surface, _, cmd = name.partition(":")
        return "slash:%s:/%s" % (surface, cmd.lstrip("/"))
    if kind in ("cli", "tool", "rpc", "preload", "ui", "cfg", "ipc"):
        return s
    return None


def main():
    errors = []
    out = []
    ids = set()
    for f in FEATURES:
        fid = f["id"]
        if fid in ids:
            errors.append("duplicate id " + fid)
        ids.add(fid)
        if not re.fullmatch(r"[a-z0-9]+(?:-[a-z0-9]+)*", fid):
            errors.append("bad id " + fid)
        if f["tier"] not in ("exclusive", "shared", "core", "ui", "ops"):
            errors.append("bad tier %s %s" % (fid, f["tier"]))
        srcs = []
        for src in f["sources"]:
            path, quote = src[0], src[1]
            hint = src[2] if len(src) > 2 else None
            if len(quote.split()) > 20:
                errors.append("%s: quote over 20 words: %s" % (fid, quote))
            line = resolve(path, quote, hint)
            if line is None:
                errors.append("%s: quote not found in %s: %r" % (fid, path, quote))
                continue
            srcs.append({"file": path, "line": line, "quote": norm(quote)})
        if not srcs:
            errors.append(fid + ": no resolvable source")
        srcs = sorted({(s["file"], s["line"], s["quote"]): s for s in srcs}.values(), key=lambda s: (s["file"], s["line"], s["quote"]))
        surfaces = sorted(set(f.get("surfaces", [])))
        for s in surfaces:
            if not check_surface(s):
                errors.append("%s: unknown surface %s" % (fid, s))
        seeds = set(x for x in (seed_of(s) for s in surfaces) if x)
        for s in f.get("seeds", []):
            if not s.startswith(SEED_PREFIXES):
                errors.append("%s: bad seed %s" % (fid, s))
            if s.startswith("gopkg:"):
                rel = s.split("github.com/Sahaj-Tech-ltd/overkill/", 1)[-1]
                if not os.path.isdir(os.path.join(ROOT, rel)):
                    errors.append("%s: missing package %s" % (fid, s))
            seeds.add(s)
        rec = {
            "id": fid,
            "name": f["name"],
            "category": f["category"],
            "claim": f["claim"],
            "sources": srcs,
            "tier": f["tier"],
            "seeds": sorted(seeds),
            "surfaces": surfaces,
            "status": "unmapped",
        }
        if f.get("notes"):
            rec["notes"] = f["notes"]
        out.append(rec)
    if errors:
        for e in errors:
            print("ERROR", e)
        sys.exit(1)
    out.sort(key=lambda r: r["id"])
    with open(os.path.join(HERE, "features.json"), "w", encoding="utf-8", newline="\n") as fh:
        json.dump({"features": out}, fh, indent=1, ensure_ascii=False)
        fh.write("\n")
    by_tier, by_cat = {}, {}
    for r in out:
        by_tier[r["tier"]] = by_tier.get(r["tier"], 0) + 1
        by_cat[r["category"]] = by_cat.get(r["category"], 0) + 1
    print(json.dumps({"features": len(out), "tier": dict(sorted(by_tier.items())), "category": dict(sorted(by_cat.items()))}, sort_keys=False))


if __name__ == "__main__":
    main()
