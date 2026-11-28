// Command goextract builds a source-deterministic graph of the Overkill Go
// module: packages, declarations, struct fields, references, interface
// dispatch, and the bridges (JSON-RPC methods, HTTP routes, cobra commands,
// agent tools, config keys, event types, slash commands) that connect Go
// code to the desktop/TUI front ends.
//
// The same commit always produces byte-identical output: nodes are sorted
// by id, edges by (from,to,kind,file,line), there are no timestamps, and no
// map is iterated without sorting where order could leak into the output.
//
// Usage (from this directory):
//
//	GOFLAGS=-mod=mod GOPROXY=off GOWORK=off go run . -repo ../../.. -out ../../../docs/featuremap/raw/go.json
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

func main() {
	repoFlag := flag.String("repo", "../../..", "repository root (directory containing the main go.mod)")
	outFlag := flag.String("out", "", "output path (default <repo>/docs/featuremap/raw/go.json)")
	goosFlag := flag.String("goos", "windows,linux", "comma-separated GOOS values to load and union")
	flag.Parse()

	repo, err := filepath.Abs(*repoFlag)
	check(err)
	modPath, err := readModulePath(filepath.Join(repo, "go.mod"))
	check(err)
	out := *outFlag
	if out == "" {
		out = filepath.Join(repo, "docs", "featuremap", "raw", "go.json")
	}

	g := newGraph()
	for _, goos := range strings.Split(*goosFlag, ",") {
		goos = strings.TrimSpace(goos)
		if goos == "" {
			continue
		}
		g.allGOOS = append(g.allGOOS, goos)
		g.curGOOS = goos
		pkgs := load(repo, goos)
		l := newLoader(g, repo, modPath, pkgs)
		l.run()
		fmt.Fprintf(os.Stderr, "goextract: GOOS=%s packages=%d\n", goos, len(l.pkgs))
	}
	g.curGOOS = ""

	nodes, edges, st := g.finish()
	check(os.MkdirAll(filepath.Dir(out), 0o755))
	f, err := os.Create(out)
	check(err)
	check(writeGraph(f, "go", nodes, edges))
	check(f.Close())

	fmt.Fprintf(os.Stderr, "goextract: wrote %s\n", out)
	fmt.Fprintf(os.Stderr, "goextract: nodes=%d edges=%d dangling_dropped=%d\n", st.Nodes, st.Edges, st.Dangling)
	printCounts("node", st.NodeKinds)
	printCounts("edge", st.EdgeKinds)
}

func printCounts(label string, m map[string]int) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(os.Stderr, "goextract:   %s %-10s %d\n", label, k, m[k])
	}
}

func load(repo, goos string) []*packages.Package {
	env := []string{}
	override := map[string]string{
		"GOOS":        goos,
		"GOARCH":      "amd64",
		"CGO_ENABLED": "0",
		// readonly: loading must never rewrite the main module's go.mod/go.sum.
		"GOFLAGS":     "-mod=readonly",
		"GOPROXY":     "off",
		"GOWORK":      "off",
		"GOTOOLCHAIN": "local",
	}
	for _, kv := range os.Environ() {
		k := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			k = kv[:i]
		}
		if _, ok := override[strings.ToUpper(k)]; ok {
			continue
		}
		env = append(env, kv)
	}
	for _, k := range sortedStrKeys(override) {
		env = append(env, k+"="+override[k])
	}
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedModule,
		Dir:   repo,
		Env:   env,
		Tests: false,
	}
	pkgs, err := packages.Load(cfg, "./...")
	check(err)
	var errs []string
	for _, p := range pkgs {
		for _, e := range p.Errors {
			errs = append(errs, p.PkgPath+": "+e.Error())
		}
	}
	sort.Strings(errs)
	for i, e := range errs {
		if i >= 20 {
			fmt.Fprintf(os.Stderr, "goextract: ... %d more load errors\n", len(errs)-20)
			break
		}
		fmt.Fprintf(os.Stderr, "goextract: load error (GOOS=%s): %s\n", goos, e)
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].PkgPath < pkgs[j].PkgPath })
	return pkgs
}

func sortedStrKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func readModulePath(gomod string) (string, error) {
	f, err := os.Open(gomod)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "module ") {
			return strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "module")), `"`), nil
		}
	}
	return "", fmt.Errorf("no module line in %s", gomod)
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "goextract:", err)
		os.Exit(1)
	}
}
