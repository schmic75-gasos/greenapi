package main

import (
	"bufio"
	"encoding/binary"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Segment je neměnný základ: objekty v Hilbertově pořadí, takže pořadové číslo objektu je zároveň jeho poloha.
const offEvery, boxEvery, fanout = 16, 32, 16

type Meta struct {
	Seq, Time          int64
	Objects, Nodes     int
	Tagged             [3]int
	Built              int64
	Source, UpdatesURL string
}
type Segment struct {
	dir                string
	Meta               Meta
	obj                []byte
	off                []uint64
	box                [][]Box
	terms, ids, member *Seq
	nodes              *NodeStore
	dict               *Dict
	tok                *TokenDict
}

func openSegment(dir string) (s *Segment, err error) {
	s = &Segment{dir: dir, dict: &Dict{}, tok: &TokenDict{}}
	b, err := os.ReadFile(dir + "/meta.json")
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(b, &s.Meta); err != nil {
		return nil, err
	}
	if s.obj, err = mmap(dir + "/obj"); err != nil {
		return nil, err
	}
	o, err := mmap(dir + "/off")
	if err != nil {
		return nil, err
	}
	s.off = asU64(o)
	bx, err := mmap(dir + "/box")
	if err != nil {
		return nil, err
	}
	s.box = [][]Box{fromBytes[Box](bx)}
	for l := s.box[0]; len(l) > 1; l = s.box[len(s.box)-1] {
		up := make([]Box, (len(l)+fanout-1)/fanout)
		for i := range up {
			up[i] = emptyBox()
			for _, c := range l[i*fanout : min(len(l), (i+1)*fanout)] {
				up[i].union(c)
			}
		}
		s.box = append(s.box, up)
	}
	for _, x := range []struct {
		p **Seq
		n string
	}{{&s.terms, "term"}, {&s.ids, "id"}, {&s.member, "mem"}} {
		if *x.p, err = openSeq(dir + "/" + x.n); err != nil {
			return nil, err
		}
	}
	if s.nodes, err = openNodes(dir + "/node"); err != nil {
		return nil, err
	}
	for n, v := range map[string]any{"dict": s.dict, "tok": s.tok} {
		f, err := os.Open(dir + "/" + n)
		if err != nil {
			return nil, err
		}
		err = gob.NewDecoder(bufio.NewReader(f)).Decode(v)
		f.Close()
		if err != nil {
			return nil, err
		}
	}
	s.dict.index()
	s.tok.index()
	return s, nil
}

// raw vrátí zakódovaný objekt. Reader si pamatuje polohu, takže souvislé čtení neskáče.
type Reader struct {
	s        *Segment
	ord, pos int
	b        []byte
}

func (s *Segment) reader() *Reader { return &Reader{s: s, ord: -1} }
func (r *Reader) at(ord int) []byte {
	if r.ord < 0 || ord < r.ord || ord/offEvery != r.ord/offEvery {
		r.ord, r.pos = ord/offEvery*offEvery, int(r.s.off[ord/offEvery])
	}
	d := dec{b: r.s.obj, p: r.pos}
	n := int(d.u())
	for r.ord < ord {
		d.p += n
		r.ord++
		r.pos = d.p
		n = int(d.u())
	}
	return r.s.obj[d.p : d.p+n]
}
func (s *Segment) get(ord int) *Obj { return decode(s.reader().at(ord), s.dict) }
func (s *Segment) find(key uint64) int {
	c := s.ids.cursor()
	if c.seek(key) && c.cur&^ordMask == key {
		return int(c.cur & ordMask)
	}
	return -1
}

// ranges vrátí souvislé úseky pořadí, ve kterých mohou ležet objekty z výřezu.
func (s *Segment) ranges(b Box) (out [][2]int) {
	var walk func(l, i int)
	walk = func(l, i int) {
		x := s.box[l][i]
		if !x.hit(b) {
			return
		}
		if l == 0 || b.covers(x) {
			span := boxEvery
			for k := 0; k < l; k++ {
				span *= fanout
			}
			a, z := i*span, min((i+1)*span, s.Meta.Objects)
			if n := len(out); n > 0 && out[n-1][1] == a {
				out[n-1][1] = z
			} else {
				out = append(out, [2]int{a, z})
			}
			return
		}
		for c := i * fanout; c < min(len(s.box[l-1]), (i+1)*fanout); c++ {
			walk(l-1, c)
		}
	}
	if len(s.box[0]) > 0 {
		walk(len(s.box)-1, 0)
	}
	return
}

// ---- Polohy všech uzlů podle ID, potřebné pro minutové změny
const nodeBlock = 64

type NodeWriter struct {
	w          *bufio.Writer
	f          *os.File
	path       string
	first, off []uint64
	n          int
	pos        uint64
	id         int64
	p          Pt
	b          []byte
}

func newNodeWriter(path string) *NodeWriter {
	f, err := os.Create(path)
	must(err)
	return &NodeWriter{w: bufio.NewWriterSize(f, 1<<20), f: f, path: path}
}
func (w *NodeWriter) Add(id int64, p Pt) {
	if w.n > 0 && id <= w.id {
		panic("uzly nejsou seřazené podle ID")
	}
	if w.n%nodeBlock == 0 {
		w.first, w.off = append(w.first, uint64(id)), append(w.off, w.pos)
		w.id, w.p = id, Pt{}
	}
	w.b = binary.AppendUvarint(w.b[:0], uint64(id-w.id))
	w.b = binary.AppendVarint(w.b, int64(p.Lat)-int64(w.p.Lat))
	w.b = binary.AppendVarint(w.b, int64(p.Lon)-int64(w.p.Lon))
	w.w.Write(w.b)
	w.pos += uint64(len(w.b))
	w.id, w.p = id, p
	w.n++
}
func (w *NodeWriter) Close() {
	must(w.w.Flush())
	must(w.f.Close())
	must(writeU64(w.path+".idx", append(append([]uint64{uint64(w.n)}, w.first...), w.off...)))
}

type NodeStore struct {
	data       []byte
	first, off []uint64
	n          int
}

func openNodes(path string) (*NodeStore, error) {
	d, err := mmap(path)
	if err != nil {
		return nil, err
	}
	x, err := mmap(path + ".idx")
	if err != nil {
		return nil, err
	}
	a := asU64(x)
	k := (len(a) - 1) / 2
	return &NodeStore{d, a[1 : 1+k], a[1+k:], int(a[0])}, nil
}

type NodeCursor struct {
	s   *NodeStore
	blk int
	id  [nodeBlock]int64
	p   [nodeBlock]Pt
	n   int
}

func (s *NodeStore) cursor() *NodeCursor { return &NodeCursor{s: s, blk: -1} }
func (c *NodeCursor) load(b int) {
	d := dec{b: c.s.data, p: int(c.s.off[b])}
	c.blk, c.n = b, min(nodeBlock, c.s.n-b*nodeBlock)
	id, la, lo := int64(c.s.first[b]), int64(0), int64(0)
	for i := 0; i < c.n; i++ {
		id += int64(d.u())
		la += d.i()
		lo += d.i()
		c.id[i], c.p[i] = id, Pt{int32(la), int32(lo)}
	}
}
func (c *NodeCursor) get(id int64) Pt {
	f := c.s.first
	if c.blk < 0 || uint64(id) < f[c.blk] || c.blk+1 < len(f) && uint64(id) >= f[c.blk+1] {
		b := sort.Search(len(f), func(i int) bool { return f[i] > uint64(id) }) - 1
		if b < 0 {
			return Pt{noCoord, 0}
		}
		c.load(b)
	}
	if i, ok := slices.BinarySearch(c.id[:c.n], id); ok {
		return c.p[i]
	}
	return Pt{noCoord, 0}
}

// ---- Slovník slov pro našeptávání a překlepy
type TokenDict struct {
	Words []string
	Count []uint32
	mask  []uint32
}

func wordMask(s string) (m uint32) {
	for i := 0; i < len(s); i++ {
		m |= 1 << (s[i] & 31)
	}
	return
}
func (t *TokenDict) index() {
	t.mask = make([]uint32, len(t.Words))
	for i, w := range t.Words {
		t.mask[i] = wordMask(w)
	}
}

// searchTerms: p = sídlo, n = pojmenovaný objekt, a = adresa.
func searchTerms(o *Obj, city func(Pt) string, emit func(kind byte, word string)) {
	name, num := o.Get("name"), o.Get("addr:housenumber")
	if num == "" {
		num = o.Get("addr:conscriptionnumber") + " " + o.Get("addr:streetnumber")
	}
	c := ""
	if name != "" || num != " " {
		if c = o.Get("addr:city"); c == "" {
			c = city(o.Box.center())
		}
	}
	put := func(k byte, vals ...string) {
		for _, v := range vals {
			if v != "" {
				for _, w := range tokens(v) {
					emit(k, w)
				}
			}
		}
	}
	if name != "" {
		names := []string{name, o.Get("alt_name"), o.Get("short_name"), o.Get("name:cs"), o.Get("official_name"), o.Get("old_name"), o.Get("brand")}
		if o.Get("place") != "" {
			put('p', names...)
		}
		put('n', append(names, c, o.Get("addr:street"))...)
	}
	if num != " " {
		put('a', num, o.Get("addr:street"), o.Get("addr:place"), o.Get("addr:suburb"), o.Get("addr:postcode"), c)
	}
}

// objTerms vyjmenuje všechny položky invertovaného indexu pro objekt.
func objTerms(o *Obj, city func(Pt) string, emit func(uint64), word func(string)) {
	for _, t := range o.Tags {
		emit(term("k", t.K))
		emit(term("k", t.K, t.V))
	}
	if len(o.Tags) > 0 {
		searchTerms(o, city, func(k byte, w string) {
			emit(term(string(k), w))
			if word != nil {
				word(w)
			}
		})
	}
}

// ---- Zápis segmentu z proudu objektů seřazených podle sortKey
type SegWriter struct {
	dir      string
	w        *bufio.Writer
	f        *os.File
	pos      uint64
	off      []uint64
	box      []Box
	cur      Box
	n        int
	b, lb    []byte
	term, id *U64Sorter
	mem      *U64Sorter
	dict     *Dict
	words    map[string]uint32
	city     func(Pt) string
	meta     Meta
}

func newSegWriter(dir string, dict *Dict, city func(Pt) string, mem int) *SegWriter {
	must(os.MkdirAll(dir, 0o755))
	f, err := os.Create(dir + "/obj")
	must(err)
	return &SegWriter{dir: dir, f: f, w: bufio.NewWriterSize(f, 1<<20), cur: emptyBox(), dict: dict, city: city, words: map[string]uint32{},
		term: newU64Sorter(dir, "t", mem), id: newU64Sorter(dir, "i", mem/4), mem: newU64Sorter(dir, "m", mem/8)}
}
func (w *SegWriter) Add(o *Obj) {
	if w.n >= ordMask {
		panic("příliš mnoho objektů pro jeden segment")
	}
	if w.n%offEvery == 0 {
		w.off = append(w.off, w.pos)
	}
	w.b = o.encode(w.b[:0], w.dict)
	w.lb = binary.AppendUvarint(w.lb[:0], uint64(len(w.b)))
	w.w.Write(w.lb)
	w.w.Write(w.b)
	w.pos += uint64(len(w.b) + len(w.lb))
	w.cur.union(o.Box)
	ord := uint64(w.n)
	objTerms(o, w.city, func(t uint64) { w.term.Add(t | ord) }, func(s string) { w.words[s]++ })
	w.id.Add(o.Key() | ord)
	for _, m := range o.Mem {
		w.mem.Add(okey(m.T, m.ID) | ord)
	}
	w.meta.Tagged[o.T]++
	w.n++
	if w.n%boxEvery == 0 {
		w.box, w.cur = append(w.box, w.cur), emptyBox()
	}
}
func (w *SegWriter) Close(meta Meta) {
	if w.n%boxEvery != 0 {
		w.box = append(w.box, w.cur)
	}
	must(w.w.Flush())
	must(w.f.Close())
	must(writeU64(w.dir+"/off", w.off))
	must(os.WriteFile(w.dir+"/box", sliceBytes(w.box), 0o644))
	for _, x := range []struct {
		s *U64Sorter
		n string
	}{{w.term, "term"}, {w.id, "id"}, {w.mem, "mem"}} {
		q, err := newSeqWriter(w.dir + "/" + x.n)
		must(err)
		x.s.Each(q.Add)
		must(q.Close())
	}
	t := &TokenDict{}
	for s := range w.words {
		t.Words = append(t.Words, strings.Clone(s))
	}
	sort.Strings(t.Words)
	for _, s := range t.Words {
		t.Count = append(t.Count, w.words[s])
	}
	for n, v := range map[string]any{"dict": w.dict, "tok": t} {
		f, err := os.Create(w.dir + "/" + n)
		must(err)
		b := bufio.NewWriter(f)
		must(gob.NewEncoder(b).Encode(v))
		must(b.Flush())
		must(f.Close())
	}
	meta.Objects, meta.Tagged = w.n, w.meta.Tagged
	b, _ := json.MarshalIndent(meta, "", " ")
	must(os.WriteFile(w.dir+"/meta.json", b, 0o644)) // zapisuje se poslední: bez něj segment neplatí
}

// ---- Třídění celých objektů na disku
type ObjSorter struct {
	dir   string
	arena []byte
	idx   [][2]uint64
	runs  []string
	lim   int
}

func (s *ObjSorter) Add(key uint64, raw []byte) {
	if len(s.arena)+len(raw)+len(s.idx)*16 > s.lim {
		s.spill()
	}
	s.idx = append(s.idx, [2]uint64{key, uint64(len(s.arena))<<24 | uint64(len(raw))})
	if len(raw) >= 1<<24 {
		panic("objekt je příliš velký")
	}
	s.arena = append(s.arena, raw...)
}
func (s *ObjSorter) spill() {
	slices.SortStableFunc(s.idx, func(a, b [2]uint64) int {
		if a[0] < b[0] {
			return -1
		} else if a[0] > b[0] {
			return 1
		}
		return 0
	})
	p := fmt.Sprintf("%s/o.%d.tmp", s.dir, len(s.runs))
	f, err := os.Create(p)
	must(err)
	w := bufio.NewWriterSize(f, 1<<20)
	var h [16]byte
	for _, x := range s.idx {
		n := x[1] & (1<<24 - 1)
		binary.LittleEndian.PutUint64(h[:], x[0])
		binary.LittleEndian.PutUint64(h[8:], n)
		w.Write(h[:])
		w.Write(s.arena[x[1]>>24 : x[1]>>24+n])
	}
	must(w.Flush())
	must(f.Close())
	s.runs, s.arena, s.idx = append(s.runs, p), s.arena[:0], s.idx[:0]
}
func (s *ObjSorter) Each(fn func([]byte)) {
	s.spill()
	s.arena, s.idx = nil, nil
	var h heap
	type run struct {
		r *bufio.Reader
		f *os.File
		n int
	}
	rs := make([]run, len(s.runs))
	head := func(i int) (uint64, bool) {
		var b [16]byte
		if _, err := readFull(rs[i].r, b[:]); err != nil {
			rs[i].f.Close()
			os.Remove(s.runs[i])
			return 0, false
		}
		rs[i].n = int(binary.LittleEndian.Uint64(b[8:]))
		return binary.LittleEndian.Uint64(b[:]), true
	}
	for i, p := range s.runs {
		f, err := os.Open(p)
		must(err)
		rs[i] = run{r: bufio.NewReaderSize(f, 1<<20), f: f}
		if k, ok := head(i); ok {
			h.push(hitem{k, uint32(i)})
		}
	}
	var buf []byte
	for len(h) > 0 {
		i := int(h[0].v)
		buf = slices.Grow(buf[:0], rs[i].n)[:rs[i].n]
		_, err := readFull(rs[i].r, buf)
		must(err)
		fn(buf)
		if k, ok := head(i); ok {
			h[0].k = k
			h.down(0)
		} else {
			h.pop()
		}
	}
}

func segDirs(data string) []string {
	m, _ := filepath.Glob(data + "/seg-*/meta.json")
	for i := range m {
		m[i] = filepath.Dir(m[i])
	}
	sort.Strings(m)
	return m
}
