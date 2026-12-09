#!/usr/bin/env python3
"""Deterministic raw surface inventory for the feature catalog.

Scans the source tree with fixed regexes and writes
docs/featuremap/raw/surfaces.json: every CLI Use: string, agent tool name,
slash command, JSON-RPC method, HTTP route, Electron preload API / IPC channel,
desktop dialog/section and team-palette entry, each with file:line.

No timestamps, sorted output, no network. Run from the repo root:
    python tools/featuremap/surfaces.py
"""
import json
import os
import re
import sys

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
SKIP_DIRS = {"node_modules", ".git", "dist", "build", "book", "vendor", "testdata", "out", "release"}


def rel(p):
    return os.path.relpath(p, ROOT).replace(os.sep, "/")


def walk(sub, exts):
    base = os.path.join(ROOT, sub)
    out = []
    for d, dirs, files in os.walk(base):
        dirs[:] = sorted(x for x in dirs if x not in SKIP_DIRS)
        for f in sorted(files):
            if f.endswith(exts) and not f.endswith("_test.go") and ".test." not in f:
                out.append(os.path.join(d, f))
    return sorted(out)


def lines(p):
    with open(p, encoding="utf-8", errors="replace") as fh:
        return fh.read().split("\n")


items = []


def add(kind, name, path, line, **extra):
    rec = {"kind": kind, "name": name, "file": rel(path), "line": line}
    rec.update(extra)
    items.append(rec)


# ---- Go ----
RE_USE = re.compile(r'Use:\s*"([^"]+)"')
RE_NAME_LIT = re.compile(r'func \([^)]*\) Name\(\) string\s*\{\s*return "([^"]+)"')
RE_NAME_FUNC = re.compile(r'func \([^)]*\) Name\(\) string\s*\{\s*$')
RE_RET = re.compile(r'^\s*return "([^"]+)"')
RE_NAMELIST = re.compile(r'range \[\]string\{([^}]*)\}')
RE_TABLE_TOOL = re.compile(r'^\s*\{"([a-z]+_[a-z_]+)", "')
RE_RPC_CASE = re.compile(r'case ((?:"[a-z_]+\.[a-zA-Z_.]+"(?:,\s*)?)+):')
RE_SLASH_CASE = re.compile(r'case ((?:"/[a-z_-]+"(?:,\s*)?)+):')
RE_RPC_REG = re.compile(r'\.Register\("([a-z_]+(?:\.[a-z_]+)*)"')
RE_RPC_MAP = re.compile(r'^\s*"([a-z_]+\.[a-z_.]+)":\s*(?:func|\w+Handler|\w+\()')
FILEISH = re.compile(r'\.(mod|json|toml|txt|py|sum|lock|yaml|yml|md)$')
RE_HTTP = re.compile(r'(?:HandleFunc|Handle)\("([^"]+)"')
RE_STR = re.compile(r'"([^"]+)"')

TOOL_DIRS = ("internal/tools", "internal/childruntime", "internal/toolsmcp", "cmd/overkill")
for p in walk("cmd", (".go",)) + walk("internal", (".go",)):
    r = rel(p)
    ls = lines(p)
    is_tool_file = r.startswith(TOOL_DIRS)
    for i, ln in enumerate(ls, 1):
        m = RE_USE.search(ln)
        if m:
            add("cli", m.group(1), p, i)
        if r.startswith("cmd/"):
            # Subcommands whose Use: is built from a variable (fixed patterns).
            for s in re.findall(r'(?:ActionCmd|ToggleCmd)\("([a-z-]+)",', ln):
                add("cli", s, p, i, dynamic=True)
            m = re.search(r'use, method := "([a-z-]+)",', ln) or re.search(r'use, method = "([a-z-]+)",', ln)
            if m:
                add("cli", m.group(1), p, i, dynamic=True)
            m = re.search(r'for _, verb := range \[\]string\{([^}]*)\}', ln)
            if m:
                for s in RE_STR.findall(m.group(1)):
                    add("cli", s, p, i, dynamic=True)
        m = RE_NAME_LIT.search(ln)
        if m and is_tool_file:
            add("tool", m.group(1), p, i)
        elif RE_NAME_FUNC.search(ln) and is_tool_file and i < len(ls):
            m2 = RE_RET.match(ls[i])
            if m2:
                add("tool", m2.group(1), p, i + 1)
        if is_tool_file:
            m = RE_NAMELIST.search(ln)
            if m:
                for s in RE_STR.findall(m.group(1)):
                    if re.fullmatch(r"[a-z]+_[a-z_]+", s) and not s.startswith("max_"):
                        add("tool", s, p, i)
            m = RE_TABLE_TOOL.match(ln)
            if m and r.startswith("internal/tools/coordination"):
                add("tool", m.group(1), p, i)
        m = RE_RPC_CASE.search(ln)
        if m:
            for s in RE_STR.findall(m.group(1)):
                if not FILEISH.search(s):
                    add("rpc", s, p, i)
        if "settings.Register(" not in ln:
            for s in RE_RPC_REG.findall(ln):
                add("rpc", s, p, i)
        m = RE_RPC_MAP.match(ln)
        if m and not FILEISH.search(m.group(1)):
            add("rpc", m.group(1), p, i)
        m = RE_SLASH_CASE.search(ln)
        if m:
            for s in RE_STR.findall(m.group(1)):
                add("slash", "core:" + s if not r.startswith("internal/gateway") else "gateway:" + s, p, i)
        for s in RE_HTTP.findall(ln):
            add("http", s, p, i)
    if r == "internal/agent/slash_commands.go":
        in_map = False
        for i, ln in enumerate(ls, 1):
            if ln.startswith("var knownCommands = map[string]string{"):
                in_map = True
                continue
            if in_map:
                if ln.startswith("}"):
                    break
                m = re.match(r'\s*"([a-z]+)":', ln)
                if m:
                    add("slash", "core:/" + m.group(1), p, i)

# ---- desktop ----
RE_DESK_SLASH = re.compile(r"\{command:'(/[^']+)'")
RE_PAL = re.compile(r"add\('([^']+)', ['`]([^'`]{3,140})['`]")
RE_PAL_HINT = re.compile(r", '(/[a-z-]+)'\)")
RE_INVOKE = re.compile(r"invoke\('([a-z]+:[A-Za-z0-9:-]+)'")
RE_NS = re.compile(r"^\s*(\w+): Object\.freeze\(Object\.fromEntries\(\[([^\]]+)\]")
RE_TPL = re.compile(r"`([a-z]+:[a-z]+):\$\{name\}`")
RE_EXPOSE = re.compile(r"exposeInMainWorld\('(\w+)'")
RE_DIRECT = re.compile(r"^\s*(\w+): (?:\w+|\([^)]*\)) => ipcRenderer\.invoke\('([^']+)'")
RE_UI = re.compile(r'<(section|dialog|nav|aside)\b[^>]*\bid="([^"]+)"')
RE_IPCMAIN = re.compile(r"(?:handle|ipcMain\.handle)\(\s*['\"]([a-z]+:[A-Za-z0-9:-]+)['\"]")

for p in walk("desktop/src", (".js", ".cjs", ".html")):
    r = rel(p)
    ls = lines(p)
    world = None
    for i, ln in enumerate(ls, 1):
        for s in RE_DESK_SLASH.findall(ln):
            add("slash", "desktop:" + s, p, i)
        if r == "desktop/src/team.js":
            for g, label in RE_PAL.findall(ln):
                add("palette", g + " | " + label, p, i)
            for s in RE_PAL_HINT.findall(ln):
                add("slash", "desktop:" + s, p, i)
            m = re.match(r"\s*\{name: '([a-z][a-z-]*)', description: '", ln)
            if m:
                add("slash", "desktop:/" + m.group(1), p, i)
        if r.endswith("index.html"):
            for tag, ident in RE_UI.findall(ln):
                add("ui", ("remote#" if "remote-page" in r else "desktop#") + ident, p, i, tag=tag)
            for tag, ident in re.findall(r'<([a-z]+)\b[^>]*\bid="([^"]+)"', ln):
                if tag not in ("section", "dialog", "nav", "aside"):
                    add("ui_element", ("remote#" if "remote-page" in r else "desktop#") + ident, p, i, tag=tag)
    if r == "desktop/src/preload.cjs":
        text = chr(10).join(ls)
        def lineof(off):
            return text.count(chr(10), 0, off) + 1
        worlds = [(m.start(), m.group(1)) for m in RE_EXPOSE.finditer(text)]
        def world_at(off):
            w = "overkill"
            for start, name in worlds:
                if start <= off:
                    w = name
            return w
        for m in re.finditer(r"(\w+): Object\.freeze\(Object\.fromEntries\(\[([^\]]+)\]\s*\.map\(name => \[name, input => ipcRenderer\.invoke\(`([a-z]+:[a-z]+):\$\{name\}`", text):
            for nm in RE_STR.findall(m.group(2).replace("'", '"')):
                add("preload", world_at(m.start()) + "." + m.group(1) + "." + nm, p, lineof(m.start()), ipc=m.group(3) + ":" + nm)
        for m in re.finditer(r"exposeInMainWorld\('(\w+)', Object\.freeze\(Object\.fromEntries\(\[([^\]]+)\]\s*\.map\(name => \[name, input => ipcRenderer\.invoke\(`([a-z]+:[a-z]+):\$\{name\}`", text):
            for nm in RE_STR.findall(m.group(2).replace("'", '"')):
                add("preload", m.group(1) + "." + nm, p, lineof(m.start()), ipc=m.group(3) + ":" + nm)
        for m in re.finditer(r"^\s*(\w+): Object\.freeze\(\{(.*?)\}\)", text, re.M):
            for k, ch in re.findall(r"(\w+): [^,]*?ipcRenderer\.invoke\('([^']+)'", m.group(2)):
                add("preload", world_at(m.start()) + "." + m.group(1) + "." + k, p, lineof(m.start()), ipc=ch)
        for m in re.finditer(r"^\s*(\w+): (?:\w+|\([^)]*\)) => ipcRenderer\.invoke\('([^']+)'", text, re.M):
            add("preload", world_at(m.start()) + "." + m.group(1), p, lineof(m.start()), ipc=m.group(2))
        for m in re.finditer(r"ipcRenderer\.on\('([^']+)'", text):
            add("ipc_event", m.group(1), p, lineof(m.start()))

# ---- tui ----
RE_TUI_ID = re.compile(r'^\s*id: "([^"]+)"')
for p in walk("tui/src", (".ts", ".tsx")):
    for i, ln in enumerate(lines(p), 1):
        m = RE_TUI_ID.match(ln)
        if m and p.endswith("builtin.ts"):
            add("slash", "tui:" + m.group(1), p, i)

seen = set()
uniq = []
for it in sorted(items, key=lambda x: (x["kind"], x["name"], x["file"], x["line"])):
    k = (it["kind"], it["name"], it["file"], it["line"])
    if k in seen:
        continue
    seen.add(k)
    uniq.append(it)

out_dir = os.path.join(ROOT, "docs", "featuremap", "raw")
os.makedirs(out_dir, exist_ok=True)
with open(os.path.join(out_dir, "surfaces.json"), "w", encoding="utf-8", newline="\n") as fh:
    json.dump({"source": "surfaces", "items": uniq}, fh, indent=1, ensure_ascii=False, sort_keys=True)
    fh.write("\n")
counts = {}
for it in uniq:
    counts[it["kind"]] = counts.get(it["kind"], 0) + 1
print(json.dumps(counts, sort_keys=True))
