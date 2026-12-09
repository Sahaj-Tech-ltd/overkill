package codeintel

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
)

// SCIP symbol roles (scip.proto SymbolRole).
const (
	RoleDefinition        = 0x1
	RoleImport            = 0x2
	RoleWriteAccess       = 0x4
	RoleReadAccess        = 0x8
	RoleGenerated         = 0x10
	RoleTest              = 0x20
	RoleForwardDefinition = 0x40
)

// Occurrence is one SCIP occurrence: a symbol at a source range.
type Occurrence struct {
	Symbol   string `json:"symbol"`
	Path     string `json:"path"`
	Line     int    `json:"line"` // 1-based
	Col      int    `json:"col"`  // 1-based (in the index's position encoding)
	EndLine  int    `json:"end_line"`
	EndCol   int    `json:"end_col"`
	Roles    int32  `json:"roles"`
	EncStart int    `json:"enclosing_start,omitempty"` // 1-based enclosing range lines, when the indexer emits them
	EncEnd   int    `json:"enclosing_end,omitempty"`
}

// SymbolInfo is SCIP SymbolInformation, reduced to what navigation shows.
type SymbolInfo struct {
	Symbol        string   `json:"symbol"`
	DisplayName   string   `json:"display_name,omitempty"`
	Kind          int32    `json:"kind,omitempty"`
	Documentation []string `json:"documentation,omitempty"`
	Enclosing     string   `json:"enclosing,omitempty"`
	Implements    []string `json:"implements,omitempty"` // relationships with is_implementation
	External      bool     `json:"external,omitempty"`
}

// NavIndex is a repository's precise navigation data, ingested from one or
// more .scip files.
type NavIndex struct {
	Format      int
	Sources     []string // .scip files ingested
	Tools       []string // indexer name and version
	ProjectRoot string
	Occurrences []Occurrence
	Symbols     map[string]SymbolInfo
	Ingested    time.Time

	bySymbol map[string][]int
	byPath   map[string][]int
	byName   map[string][]string // lower-cased descriptor name → symbols
	byNoVer  map[string][]string // symbol without package version → symbols
}

const navFormat = 1

// ParseSCIP decodes a SCIP index (the Protobuf Index message) without the
// generated bindings, reading only the fields navigation needs.
func ParseSCIP(data []byte) (*NavIndex, error) {
	nav := &NavIndex{Format: navFormat, Symbols: map[string]SymbolInfo{}}
	err := eachField(data, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		switch num {
		case 1: // metadata
			return parseMetadata(v, nav)
		case 2: // documents
			return parseDocument(v, nav)
		case 3: // external_symbols
			info, err := parseSymbolInfo(v)
			if err != nil {
				return err
			}
			info.External = true
			if _, ok := nav.Symbols[info.Symbol]; !ok {
				nav.Symbols[info.Symbol] = info
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scip: %w", err)
	}
	return nav, nil
}

// eachField walks the top-level fields of a message. Bytes fields pass their
// payload in v; varints pass their value in n.
func eachField(b []byte, fn func(protowire.Number, protowire.Type, []byte, uint64) error) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch typ {
		case protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			if err := fn(num, typ, v, 0); err != nil {
				return err
			}
			b = b[m:]
		case protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			if err := fn(num, typ, nil, v); err != nil {
				return err
			}
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

func parseMetadata(b []byte, nav *NavIndex) error {
	return eachField(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		switch num {
		case 2: // tool_info
			name, version := "", ""
			_ = eachField(v, func(n protowire.Number, t protowire.Type, s []byte, _ uint64) error {
				if t == protowire.BytesType {
					switch n {
					case 1:
						name = string(s)
					case 2:
						version = string(s)
					}
				}
				return nil
			})
			nav.Tools = append(nav.Tools, strings.TrimSpace(name+" "+version))
		case 3:
			if typ == protowire.BytesType {
				nav.ProjectRoot = string(v)
			}
		}
		return nil
	})
}

func parseDocument(b []byte, nav *NavIndex) error {
	var rel string
	var occs, infos [][]byte
	err := eachField(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		switch num {
		case 1:
			rel = filepath.ToSlash(string(v))
		case 2:
			occs = append(occs, v)
		case 3:
			infos = append(infos, v)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, raw := range infos {
		info, err := parseSymbolInfo(raw)
		if err != nil {
			return err
		}
		info.Symbol = scopeLocal(info.Symbol, rel)
		nav.Symbols[info.Symbol] = info
	}
	for _, raw := range occs {
		o, err := parseOccurrence(raw)
		if err != nil {
			return err
		}
		if o.Symbol == "" {
			continue
		}
		o.Symbol = scopeLocal(o.Symbol, rel)
		o.Path = rel
		nav.Occurrences = append(nav.Occurrences, o)
	}
	return nil
}

// scopeLocal makes a document-local symbol ("local 12") unique to its
// document ("local 12 path/to/file.go"): SCIP numbers locals per document,
// so the same "local N" in two files names two different things.
func scopeLocal(sym, rel string) string {
	if strings.HasPrefix(sym, "local ") && strings.Count(sym, " ") == 1 {
		return sym + " " + rel
	}
	return sym
}

// rangeOf turns SCIP's [startLine, startChar, (endLine,) endChar] (0-based)
// into 1-based positions.
func rangeOf(r []int32) (line, col, endLine, endCol int, ok bool) {
	switch len(r) {
	case 3:
		return int(r[0]) + 1, int(r[1]) + 1, int(r[0]) + 1, int(r[2]) + 1, true
	case 4:
		return int(r[0]) + 1, int(r[1]) + 1, int(r[2]) + 1, int(r[3]) + 1, true
	}
	return 0, 0, 0, 0, false
}

func packedInt32(v []byte, typ protowire.Type, n uint64, into []int32) []int32 {
	if typ == protowire.VarintType {
		return append(into, int32(n))
	}
	for len(v) > 0 {
		x, m := protowire.ConsumeVarint(v)
		if m < 0 {
			break
		}
		into = append(into, int32(x))
		v = v[m:]
	}
	return into
}

func typedRange(v []byte, single bool) []int32 {
	var f [4]int32
	_ = eachField(v, func(num protowire.Number, typ protowire.Type, _ []byte, n uint64) error {
		if typ == protowire.VarintType && num >= 1 && num <= 4 {
			f[num-1] = int32(n)
		}
		return nil
	})
	if single { // line, start_character, end_character
		return []int32{f[0], f[1], f[2]}
	}
	return []int32{f[0], f[1], f[2], f[3]}
}

func parseOccurrence(b []byte) (Occurrence, error) {
	var o Occurrence
	var rng, enc []int32
	err := eachField(b, func(num protowire.Number, typ protowire.Type, v []byte, n uint64) error {
		switch num {
		case 1:
			rng = packedInt32(v, typ, n, rng)
		case 2:
			o.Symbol = string(v)
		case 3:
			o.Roles = int32(n)
		case 7:
			enc = packedInt32(v, typ, n, enc)
		case 8:
			rng = typedRange(v, true)
		case 9:
			rng = typedRange(v, false)
		case 10:
			enc = typedRange(v, true)
		case 11:
			enc = typedRange(v, false)
		}
		return nil
	})
	if err != nil {
		return o, err
	}
	if l, c, el, ec, ok := rangeOf(rng); ok {
		o.Line, o.Col, o.EndLine, o.EndCol = l, c, el, ec
	}
	if l, _, el, _, ok := rangeOf(enc); ok {
		o.EncStart, o.EncEnd = l, el
	}
	return o, nil
}

func parseSymbolInfo(b []byte) (SymbolInfo, error) {
	var info SymbolInfo
	err := eachField(b, func(num protowire.Number, typ protowire.Type, v []byte, n uint64) error {
		switch num {
		case 1:
			info.Symbol = string(v)
		case 3:
			if len(info.Documentation) < 4 {
				info.Documentation = append(info.Documentation, clip(string(v), 2000))
			}
		case 4:
			rel, impl := "", false
			_ = eachField(v, func(rn protowire.Number, rt protowire.Type, rv []byte, rx uint64) error {
				switch rn {
				case 1:
					rel = string(rv)
				case 3:
					impl = rx != 0
				}
				return nil
			})
			if impl && rel != "" {
				info.Implements = append(info.Implements, rel)
			}
		case 5:
			info.Kind = int32(n)
		case 6:
			info.DisplayName = string(v)
		case 8:
			info.Enclosing = string(v)
		}
		return nil
	})
	return info, err
}

// Merge adds another index's data (for repositories indexed per language).
func (n *NavIndex) Merge(o *NavIndex) {
	n.Sources = append(n.Sources, o.Sources...)
	n.Tools = append(n.Tools, o.Tools...)
	if n.ProjectRoot == "" {
		n.ProjectRoot = o.ProjectRoot
	}
	n.Occurrences = append(n.Occurrences, o.Occurrences...)
	if n.Symbols == nil {
		n.Symbols = map[string]SymbolInfo{}
	}
	for k, v := range o.Symbols {
		if cur, ok := n.Symbols[k]; !ok || (cur.External && !v.External) {
			n.Symbols[k] = v
		}
	}
	n.bySymbol = nil
}

func (n *NavIndex) build() {
	if n.bySymbol != nil {
		return
	}
	n.bySymbol = map[string][]int{}
	n.byPath = map[string][]int{}
	n.byName = map[string][]string{}
	n.byNoVer = map[string][]string{}
	add := func(sym string) {
		if _, ok := n.bySymbol[sym]; ok {
			return
		}
		name := strings.ToLower(SymbolName(sym))
		if name != "" {
			n.byName[name] = append(n.byName[name], sym)
		}
		if nv := symbolWithoutVersion(sym); nv != sym {
			n.byNoVer[nv] = append(n.byNoVer[nv], sym)
		}
	}
	for i, o := range n.Occurrences {
		add(o.Symbol)
		n.bySymbol[o.Symbol] = append(n.bySymbol[o.Symbol], i)
		n.byPath[o.Path] = append(n.byPath[o.Path], i)
	}
	for sym := range n.Symbols {
		if _, ok := n.bySymbol[sym]; !ok {
			add(sym)
			n.bySymbol[sym] = nil
		}
	}
	for _, list := range n.byName {
		sort.Strings(list)
	}
}

// SymbolName is the last descriptor's name in a SCIP symbol, e.g. "Serve"
// for "scip-go gomod example.com/m v1 `example.com/m/pkg`/Server#Serve().".
// Local symbols ("local 12") have no name.
func SymbolName(sym string) string {
	if strings.HasPrefix(sym, "local ") {
		return ""
	}
	parts := splitSymbol(sym)
	if len(parts) < 5 {
		return ""
	}
	desc := strings.Join(parts[4:], " ")
	m := descNameRE.FindStringSubmatch(desc)
	if m == nil {
		return ""
	}
	return strings.Trim(m[1], "`")
}

var descNameRE = regexp.MustCompile("(`[^`]+`|[A-Za-z_$][\\w$-]*)(?:\\([^)]*\\))?[.#/:!]?(?:\\[[^\\]]*\\])?$")

// symbolContainer is the enclosing type of a member ("Server" above): the
// descriptor before the last one when it is a type descriptor (ends in #).
// Package and namespace descriptors are not containers.
func symbolContainer(sym string) string {
	parts := splitSymbol(sym)
	if len(parts) < 5 {
		return ""
	}
	desc := parts[4]
	name := SymbolName(sym)
	i := strings.LastIndex(desc, name)
	if i <= 0 || desc[i-1] != '#' {
		return ""
	}
	m := descNameRE.FindStringSubmatch(desc[:i])
	if m == nil {
		return ""
	}
	return strings.Trim(m[1], "`")
}

// splitSymbol splits "<scheme> <manager> <package> <version> <descriptors>"
// honouring SCIP's escaping of spaces as double spaces.
func splitSymbol(sym string) []string {
	var parts []string
	var cur strings.Builder
	for i := 0; i < len(sym); i++ {
		if sym[i] == ' ' {
			if i+1 < len(sym) && sym[i+1] == ' ' {
				cur.WriteByte(' ')
				i++
				continue
			}
			parts = append(parts, cur.String())
			cur.Reset()
			if len(parts) == 4 {
				parts = append(parts, sym[i+1:])
				return parts
			}
			continue
		}
		cur.WriteByte(sym[i])
	}
	return append(parts, cur.String())
}

// symbolWithoutVersion drops the package version so a caller compiled
// against v1.2 still finds the definition indexed at v1.3.
func symbolWithoutVersion(sym string) string {
	parts := splitSymbol(sym)
	if len(parts) < 5 {
		return sym
	}
	parts[3] = "."
	return strings.Join(parts, " ")
}

func saveNav(path string, n *NavIndex) error {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(n); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, buf.Bytes(), 0o600)
}

func loadNav(path string) (*NavIndex, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var n NavIndex
	if err := gob.NewDecoder(f).Decode(&n); err != nil {
		return nil, err
	}
	if n.Format != navFormat {
		return nil, fmt.Errorf("old scip cache")
	}
	return &n, nil
}
