package codeintel

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
)

// shardFormat changes whenever the on-disk layout does; older shards are
// rebuilt from scratch.
const shardFormat = 2

// FileEntry is one indexed blob. Identical content at the same path in
// several branches is stored once, with a bit per branch in Branches (the
// Zoekt layout).
type FileEntry struct {
	Path      string
	Blob      string
	Size      int64
	ModTime   int64 // on-disk files only; used for incremental reindex
	Lang      string
	Branches  uint64
	Generated bool
	Test      bool
	Content   []byte
	Symbols   []Symbol
}

// Shard is a repository's trigram index: file contents, symbols, and for
// every trigram of lower-cased content the list of (file, offset) positions
// where it occurs, varint delta-encoded.
type Shard struct {
	Format   int
	Name     string
	Root     string
	Branches []string // Branches[0] is WorktreeBranch
	Commits  []string // resolved commit per branch ("" for an unborn HEAD)
	Files    []FileEntry
	Postings map[uint32][]byte
	Built    time.Time
	BuildMS  int64
	Reused   int              // file entries carried over from the previous index
	Read     int              // file entries read and parsed this time
	Skipped  map[string]int64 // on-disk binary files left out, by path → mod time

	once      sync.Once
	lineIdx   [][]int32
	lineMu    sync.Mutex
	symByName map[string][]symRef // lower-cased name → definitions
}

type symRef struct{ file, sym int }

// IndexOptions controls one build.
type IndexOptions struct {
	Root     string
	Name     string
	Branches []string // extra git branches/tags/commits to index besides the worktree
	Force    bool     // ignore the previous index
}

// buildShard indexes root. prev, when non-nil and of the current format,
// supplies unchanged entries so only new or modified files are read and
// parsed (incremental reindex).
func buildShard(ctx context.Context, opts IndexOptions, prev *Shard) (*Shard, error) {
	start := time.Now()
	root := opts.Root
	ig := LoadIgnore(root)
	if len(opts.Branches) > 63 {
		return nil, fmt.Errorf("at most 63 branches per repository")
	}
	s := &Shard{Format: shardFormat, Name: opts.Name, Root: root, Branches: []string{WorktreeBranch}, Built: start, Skipped: map[string]int64{}}
	git := isGitRepo(ctx, root)
	head := ""
	if git {
		head, _ = gitOutput(ctx, root, "rev-parse", "--verify", "-q", "HEAD")
	}
	s.Commits = []string{strings.TrimSpace(head)}

	prevByPath := map[string]*FileEntry{}
	prevByKey := map[string]*FileEntry{}
	if prev != nil && prev.Format == shardFormat && !opts.Force {
		for i := range prev.Files {
			f := &prev.Files[i]
			prevByKey[f.Path+"\x00"+f.Blob] = f
			if f.Branches&1 != 0 {
				prevByPath[f.Path] = f
			}
		}
	}

	byKey := map[string]*FileEntry{}
	addEntry := func(f FileEntry, bit uint64) {
		key := f.Path + "\x00" + f.Blob
		if e, ok := byKey[key]; ok {
			e.Branches |= bit
			if f.ModTime != 0 {
				e.ModTime = f.ModTime
			}
			return
		}
		f.Branches = bit
		byKey[key] = &f
	}
	fresh := func(rel string, content []byte, blob string) FileEntry {
		s.Read++
		return FileEntry{Path: rel, Blob: blob, Size: int64(len(content)), Lang: langOf(rel), Generated: looksGenerated(rel, content),
			Test: isTestPath(rel), Content: content, Symbols: extractSymbols(rel, content)}
	}

	// The files on disk.
	files, err := listWorktree(ctx, root, ig)
	if err != nil {
		return nil, err
	}
	for _, sf := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if p, ok := prevByPath[sf.Path]; ok && p.Size == sf.Size && p.ModTime == sf.ModTime {
			e := *p
			e.Branches = 0
			s.Reused++
			addEntry(e, 1)
			continue
		}
		if prev != nil && !opts.Force && prev.Skipped[sf.Path] == sf.ModTime && sf.ModTime != 0 {
			s.Skipped[sf.Path] = sf.ModTime
			continue
		}
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(sf.Path)))
		if err != nil {
			continue
		}
		if looksBinary(content) {
			s.Skipped[sf.Path] = sf.ModTime
			continue
		}
		blob := blobID(content)
		var e FileEntry
		if p, ok := prevByKey[sf.Path+"\x00"+blob]; ok {
			e = *p
			e.Branches = 0
			s.Reused++
		} else {
			e = fresh(sf.Path, content, blob)
		}
		e.ModTime = sf.ModTime
		addEntry(e, 1)
	}

	// Extra branches, deduplicated against the worktree and each other.
	if len(opts.Branches) > 0 && !git {
		return nil, fmt.Errorf("%s is not a git repository; branches cannot be indexed", root)
	}
	for i, br := range opts.Branches {
		bit := uint64(1) << uint(i+1)
		commit, err := gitOutput(ctx, root, "rev-parse", "--verify", br+"^{commit}")
		if err != nil {
			return nil, fmt.Errorf("branch %q: %w", br, err)
		}
		s.Branches = append(s.Branches, br)
		s.Commits = append(s.Commits, strings.TrimSpace(commit))
		blobs, err := listRevision(ctx, root, strings.TrimSpace(commit), ig)
		if err != nil {
			return nil, err
		}
		var reader *blobReader
		for _, sf := range blobs {
			key := sf.Path + "\x00" + sf.Blob
			if _, ok := byKey[key]; ok {
				byKey[key].Branches |= bit
				continue
			}
			if p, ok := prevByKey[key]; ok {
				e := *p
				e.Branches, e.ModTime = 0, 0
				s.Reused++
				addEntry(e, bit)
				continue
			}
			if reader == nil {
				if reader, err = newBlobReader(ctx, root); err != nil {
					return nil, err
				}
			}
			content, err := reader.Read(sf.Blob)
			if err != nil {
				reader.Close()
				return nil, err
			}
			if looksBinary(content) {
				continue
			}
			addEntry(fresh(sf.Path, content, sf.Blob), bit)
		}
		if reader != nil {
			reader.Close()
		}
	}

	s.Files = make([]FileEntry, 0, len(byKey))
	for _, e := range byKey {
		s.Files = append(s.Files, *e)
	}
	sort.Slice(s.Files, func(i, j int) bool {
		if s.Files[i].Path != s.Files[j].Path {
			return s.Files[i].Path < s.Files[j].Path
		}
		return s.Files[i].Branches < s.Files[j].Branches
	})
	s.Postings = buildPostings(s.Files)
	s.BuildMS = time.Since(start).Milliseconds()
	return s, nil
}

type postingBuilder struct {
	buf      []byte
	lastFile int
	lastOff  int
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 32
	}
	return c
}

func trigramAt(b []byte, i int) uint32 {
	return uint32(lowerASCII(b[i]))<<16 | uint32(lowerASCII(b[i+1]))<<8 | uint32(lowerASCII(b[i+2]))
}

func indexableTrigram(b []byte, i int) bool {
	return !(isSpace(b[i]) && isSpace(b[i+1]) && isSpace(b[i+2]))
}

// buildPostings records every case-folded trigram position. Whitespace-only
// trigrams (indentation) are skipped: they match almost everywhere.
func buildPostings(files []FileEntry) map[uint32][]byte {
	builders := make(map[uint32]*postingBuilder, 1<<16)
	for fid := range files {
		c := files[fid].Content
		for i := 0; i+3 <= len(c); i++ {
			if !indexableTrigram(c, i) {
				continue
			}
			key := trigramAt(c, i)
			pb := builders[key]
			if pb == nil {
				pb = &postingBuilder{lastFile: -1}
				builders[key] = pb
			}
			if pb.lastFile != fid {
				pb.buf = binary.AppendUvarint(pb.buf, uint64(fid-pb.lastFile))
				pb.buf = binary.AppendUvarint(pb.buf, uint64(i))
				pb.lastFile = fid
			} else {
				pb.buf = binary.AppendUvarint(pb.buf, 0)
				pb.buf = binary.AppendUvarint(pb.buf, uint64(i-pb.lastOff))
			}
			pb.lastOff = i
		}
	}
	out := make(map[uint32][]byte, len(builders))
	for k, pb := range builders {
		out[k] = pb.buf
	}
	return out
}

// positions decodes a posting list into file → sorted offsets, restricted
// to files allowed by keep (nil keeps all).
func decodePostings(buf []byte, keep func(int) bool) map[int][]int32 {
	out := map[int][]int32{}
	file, off := -1, 0
	for len(buf) > 0 {
		d, n := binary.Uvarint(buf)
		buf = buf[n:]
		v, m := binary.Uvarint(buf)
		buf = buf[m:]
		if n <= 0 || m <= 0 {
			break
		}
		if d > 0 {
			file += int(d)
			off = int(v)
		} else {
			off += int(v)
		}
		if keep == nil || keep(file) {
			out[file] = append(out[file], int32(off))
		}
	}
	return out
}

// postingFiles counts the distinct files in a posting list cheaply enough to
// order trigrams by selectivity; the byte length is a good proxy.
func postingCost(buf []byte) int { return len(buf) }

// lineStarts returns the offsets where each line of file fid begins.
func (s *Shard) lineStarts(fid int) []int32 {
	s.lineMu.Lock()
	defer s.lineMu.Unlock()
	if s.lineIdx == nil {
		s.lineIdx = make([][]int32, len(s.Files))
	}
	if s.lineIdx[fid] == nil {
		c := s.Files[fid].Content
		starts := []int32{0}
		for i, b := range c {
			if b == '\n' && i+1 < len(c) {
				starts = append(starts, int32(i+1))
			}
		}
		s.lineIdx[fid] = starts
	}
	return s.lineIdx[fid]
}

// lineAt returns the 1-based line number containing off and that line's
// [start, end) byte range without the newline.
func (s *Shard) lineAt(fid int, off int) (line, start, end int) {
	starts := s.lineStarts(fid)
	i := sort.Search(len(starts), func(i int) bool { return int(starts[i]) > off }) - 1
	if i < 0 {
		i = 0
	}
	c := s.Files[fid].Content
	start = int(starts[i])
	end = len(c)
	if j := bytes.IndexByte(c[start:], '\n'); j >= 0 {
		end = start + j
	}
	if end > start && c[end-1] == '\r' {
		end--
	}
	return i + 1, start, end
}

// lineText returns the text of 1-based line n of file fid.
func (s *Shard) lineText(fid, n int) string {
	starts := s.lineStarts(fid)
	if n < 1 || n > len(starts) {
		return ""
	}
	_, a, b := s.lineAt(fid, int(starts[n-1]))
	return string(s.Files[fid].Content[a:b])
}

func (s *Shard) symbols() map[string][]symRef {
	s.once.Do(func() {
		s.symByName = map[string][]symRef{}
		for fi := range s.Files {
			for si, sym := range s.Files[fi].Symbols {
				k := strings.ToLower(sym.Name)
				s.symByName[k] = append(s.symByName[k], symRef{fi, si})
			}
		}
	})
	return s.symByName
}

// BranchNames lists the branches whose bits are set in mask.
func (s *Shard) BranchNames(mask uint64) []string {
	var out []string
	for i, b := range s.Branches {
		if mask&(1<<uint(i)) != 0 {
			out = append(out, b)
		}
	}
	return out
}

func (s *Shard) branchBit(name string) (uint64, bool) {
	for i, b := range s.Branches {
		if b == name || (len(s.Commits) > i && s.Commits[i] != "" && strings.HasPrefix(s.Commits[i], name) && len(name) >= 7) {
			return 1 << uint(i), true
		}
	}
	return 0, false
}

func saveShard(path string, s *Shard) error {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(s); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, buf.Bytes(), 0o600)
}

func loadShard(path string) (*Shard, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var s Shard
	if err := gob.NewDecoder(f).Decode(&s); err != nil {
		return nil, fmt.Errorf("read index %s: %w", path, err)
	}
	if s.Format != shardFormat {
		return nil, fmt.Errorf("index %s has an old format", path)
	}
	return &s, nil
}

// stale reports whether the files on disk or the indexed branches moved
// since the shard was built. It costs one `git ls-files` and a stat per file.
func (s *Shard) stale(ctx context.Context) bool {
	files, err := listWorktree(ctx, s.Root, LoadIgnore(s.Root))
	if err != nil {
		return false
	}
	indexed := map[string]*FileEntry{}
	for i := range s.Files {
		if s.Files[i].Branches&1 != 0 {
			indexed[s.Files[i].Path] = &s.Files[i]
		}
	}
	seen := 0
	for _, f := range files {
		e, ok := indexed[f.Path]
		if !ok {
			if mt, skipped := s.Skipped[f.Path]; skipped && mt == f.ModTime {
				continue
			}
			return true
		}
		seen++
		if e.Size != f.Size || e.ModTime != f.ModTime {
			return true
		}
	}
	if seen != len(indexed) {
		return true
	}
	for i := 1; i < len(s.Branches); i++ {
		c, err := gitOutput(ctx, s.Root, "rev-parse", "--verify", "-q", s.Branches[i]+"^{commit}")
		if err == nil && strings.TrimSpace(c) != s.Commits[i] {
			return true
		}
	}
	return false
}
