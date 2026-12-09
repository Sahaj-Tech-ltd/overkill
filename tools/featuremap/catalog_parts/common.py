MOD = "github.com/Sahaj-Tech-ltd/overkill/"

EX = "website/exclusives.html"
EXL = "website/exclusives.live.html"
IX = "website/index.html"
IXL = "website/index.live.html"
WR = "website/README.md"
RM = "README.md"
HF = "docs/hidden-features.md"
CM = "docs/CODEBASE_MAP.md"
AC = "docs/codebase-map/agent-core.md"
TS = "docs/codebase-map/tools-and-safety.md"
SD = "docs/codebase-map/services-and-data.md"
UI = "docs/codebase-map/ui-surfaces.md"
CC = "docs/codebase-map/cli-commands.md"
DM = "docs/codebase-map/desktop-main-process.md"
GW = "docs/gateways.md"
TE = "docs/test-everything.md"
EXG = "internal/api/exclusives.go"
ARCH = "docs/src/architecture.md"
CMDS = "docs/src/commands.md"
TOOLS = "docs/src/tools.md"
AUD = "CODE_AUDIT_TODO.md"
IMP = "IMPLEMENTATION_PLAN.md"
DEL = "DELIVERY_PLAN.md"


def pkg(*names):
    return ["gopkg:" + MOD + n for n in names]


def ipkg(*names):
    return pkg(*("internal/" + n for n in names))


def cfg(*keys):
    return ["cfg:" + k for k in keys]


def F(id, name, category, tier, claim, sources, surfaces=(), seeds=(), notes=None):
    d = {
        "id": id,
        "name": name,
        "category": category,
        "tier": tier,
        "claim": claim,
        "sources": list(sources),
        "surfaces": list(surfaces),
        "seeds": list(seeds),
    }
    if notes:
        d["notes"] = notes
    return d
