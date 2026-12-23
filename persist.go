package main

import (
	"bufio"
	"bytes"

	"crypto/sha256"
	_ "embed"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"go/scanner"
	"go/token"
	"io"
	"log"
	"os"
	"time"
	"unsafe"
)

// Silniční síť a statistiky se ukládají na disk. Po startu se jen namapují a dopočítají se změny,
// které přišly mezitím. Otisk zdrojových souborů zajistí, že po úpravě pravidel se vše postaví znovu.

//go:embed profile.go
var srcProfile []byte

//go:embed graph.go
var srcGraph []byte

//go:embed custom.go
var srcCustom []byte

//go:embed stats.go
var srcStats []byte

func graphSrc() [][]byte {
	i := bytes.Index(srcCustom, []byte("type RouteOpt struct")) // vlastnosti cest jsou před ním, hledání samotné síť nemění
	return [][]byte{srcProfile, srcGraph, srcCustom[:max(i, 0)]}
}
func graphVersion(dem bool) string {
	v := version(graphSrc()...)
	if dem {
		v += "-dem"
	}
	return v
}
func statsVersion() string { return version(srcStats) }

// graphOK a statsOK přijmou i otisk ze starší verze programu, která hashovala soubory
// i s komentáři. Ten sedí jen při bajtově stejném zdroji, takže data jsou platná.
func graphOK(v string, dem bool) bool {
	old := rawVersion(graphSrc()...)
	if dem {
		old += "-dem"
	}
	return v == graphVersion(dem) || v == old
}
func statsOK(v string) bool { return v == statsVersion() || v == rawVersion(srcStats) }

// version je otisk kódu bez komentářů a mezer. Úprava komentáře nebo formátování
// tak nevynutí stavbu sítě ani přepočet statistik, změna kódu ano.
func version(src ...[]byte) string {
	h := sha256.New()
	for _, b := range src {
		var sc scanner.Scanner
		fs := token.NewFileSet()
		sc.Init(fs.AddFile("", -1, len(b)), b, nil, 0)
		for {
			_, tok, lit := sc.Scan()
			if tok == token.EOF {
				break
			}
			if tok == token.SEMICOLON {
				continue // středníky doplňuje formátování podle zalomení řádků
			}
			fmt.Fprintf(h, "%d %s\x00", tok, lit)
		}
	}
	return "t" + fmt.Sprintf("%x", h.Sum(nil))[:15]
}
func rawVersion(src ...[]byte) string {
	h := sha256.New()
	for _, b := range src {
		h.Write(b)
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

type graphHead struct {
	Version string
	Seq     int64
	Depth   int
	Leaves  uint64 // polohy tabulek v souboru
	Cells   [levels3 + 1]uint64
	Axis    uint64
	Cut     uint64
	Rects   uint64
}
type leafRec struct {
	Off                                              uint64
	Ids, Plain, Pts, First, Edges, Ways, Cross, Attr uint32
}
type cellRec struct {
	Off uint64
	N   uint64
}
type outFile struct {
	w   *bufio.Writer
	pos uint64
}

func (o *outFile) put(b []byte) uint64 {
	at := o.pos
	o.w.Write(b)
	o.pos += uint64(len(b))
	if k := o.pos % 8; k > 0 {
		o.w.Write(make([]byte, 8-k))
		o.pos += 8 - k
	}
	return at
}

const headSize = 4096

func (n *Net) save(path string, seq int64, dem bool) error {
	f, err := os.Create(path + ".new")
	if err != nil {
		return err
	}
	defer f.Close()
	o := &outFile{w: bufio.NewWriterSize(f, 1<<20)}
	o.put(make([]byte, headSize))
	h := graphHead{Version: graphVersion(dem), Seq: seq, Depth: n.depth}
	lr := make([]leafRec, len(n.leaves))
	for i, l := range n.leaves {
		lr[i] = leafRec{o.pos, uint32(len(l.ids)), uint32(l.plain), uint32(len(l.pts)), uint32(len(l.first)), uint32(len(l.edges)), uint32(len(l.ways)), uint32(len(l.cross)), uint32(len(l.attr))}
		o.put(sliceBytes(l.ids))
		o.put(sliceBytes(l.pts))
		o.put(sliceBytes(l.first))
		o.put(sliceBytes(l.edges))
		o.put(sliceBytes(l.ways))
		o.put(sliceBytes(l.cross))
		o.put(sliceBytes(l.attr))
	}
	h.Leaves = o.put(sliceBytes(lr))
	for l := 1; l <= levels3; l++ {
		cr := make([]cellRec, len(n.cells[l]))
		for i, c := range n.cells[l] {
			cr[i] = cellRec{o.pos, uint64(len(c.v))}
			o.put(sliceBytes(c.v))
			for p := range c.d {
				o.put(sliceBytes(c.d[p]))
			}
		}
		h.Cells[l] = o.put(sliceBytes(cr))
	}
	ax := make([]int32, len(n.axis))
	for i, v := range n.axis {
		if v {
			ax[i] = 1
		}
	}
	h.Axis, h.Cut, h.Rects = o.put(sliceBytes(ax)), o.put(sliceBytes(n.cut)), o.put(sliceBytes(n.rects))
	if err = o.w.Flush(); err != nil {
		return err
	}
	b, _ := json.Marshal(h)
	if _, err = f.WriteAt(b, 0); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

type reader8 struct {
	b   []byte
	pos uint64
}

func take[T any](r *reader8, n int) []T {
	var t T
	if n == 0 {
		return nil
	}
	size := uint64(n) * uint64(unsafe.Sizeof(t))
	s := unsafe.Slice((*T)(unsafe.Pointer(&r.b[r.pos])), n)
	r.pos += (size + 7) &^ 7
	return s
}
func loadNet(path string, dem bool) (n *Net, seq int64, err error) {
	b, err := mmap(path)
	if err != nil {
		return nil, 0, err
	}
	var h graphHead
	if len(b) < headSize {
		return nil, 0, errors.New("soubor sítě je neúplný")
	}
	if err = json.NewDecoder(io.NewSectionReader(bytesAt(b[:headSize]), 0, headSize)).Decode(&h); err != nil {
		return nil, 0, err
	}
	if !graphOK(h.Version, dem) {
		return nil, 0, errors.New("uložená síť je z jiné verze programu")
	}
	at := func(p uint64) *reader8 { return &reader8{b, p} }
	n = &Net{depth: h.Depth}
	N := 1 << h.Depth
	n.axis = make([]bool, N)
	for i, v := range take[int32](at(h.Axis), N) {
		n.axis[i] = v == 1
	}
	n.cut, n.rects = take[int32](at(h.Cut), N), take[Box](at(h.Rects), N)
	n.leaves = make([]*Leaf, N)
	for i, r := range take[leafRec](at(h.Leaves), N) {
		x := at(r.Off)
		l := &Leaf{plain: int(r.Plain)}
		l.ids, l.pts, l.first, l.edges = take[int64](x, int(r.Ids)), take[Pt](x, int(r.Pts)), take[uint32](x, int(r.First)), take[Edge](x, int(r.Edges))
		l.ways, l.cross, l.attr = take[int64](x, int(r.Ways)), take[crossRef](x, int(r.Cross)), take[WayAttr](x, int(r.Attr))
		n.leaves[i] = l
	}
	for l := 1; l <= levels3; l++ {
		k := 1 << (h.Depth - int(shift[l]))
		n.cells[l] = make([]*Cell, k)
		for i, r := range take[cellRec](at(h.Cells[l]), k) {
			x, c := at(r.Off), &Cell{}
			c.v = take[uint32](x, int(r.N))
			for p := range c.d {
				c.d[p] = take[uint32](x, int(r.N*r.N))
			}
			n.cells[l][i] = c
		}
	}
	return n, h.Seq, nil
}

type bytesAt []byte

func (b bytesAt) ReadAt(p []byte, off int64) (int, error) {
	n := copy(p, b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// has říká, zda záznam změn navazuje na danou dávku.
func (s *Store) covers(seq int64) bool {
	if seq == s.seq || seq == s.seg.Meta.Seq {
		return true
	}
	for i := s.hist.n; i > 0; i-- {
		if e := s.hist.entry(i - 1); e.Act == 255 {
			if int64(e.Key) == seq {
				return true
			}
			if int64(e.Key) < seq {
				return false
			}
		}
	}
	return false
}
func (s *Store) changesSince(seq int64) (cs []Change) {
	s.hist.since(seq, func(e HEntry, a, b *Obj) { cs = append(cs, Change{e.Key, e.Act, a, b}) })
	return
}

// openGraph použije uloženou síť, jinak postaví novou, uloží ji a pracuje s uloženou, aby nezabírala haldu.
func (s *Store) openGraph() {
	path, t0 := s.dir+"/graph.bin", time.Now()
	n, seq, err := loadNet(path, s.dem != nil)
	if err == nil && !s.covers(seq) {
		err = errors.New("uložená síť nenavazuje na záznam změn")
	}
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("síť se postaví znovu: %v", err)
		}
		start := s.seg0seq
		g := buildGraph(s)
		// Změny během stavby graf nezná, ukládá se proto s číslem dávky ze začátku a doplní se níž.
		if err = g.net.Load().save(path, start, s.dem != nil); err == nil {
			n, seq, err = loadNet(path, s.dem != nil)
		}
		if err != nil {
			log.Printf("síť se nepodařilo uložit: %v", err)
			n, seq = g.net.Load(), start
		}
	}
	g := &Graph{}
	g.net.Store(n)
	s.wm.Lock()
	defer s.wm.Unlock()
	g.update(s, s.changesSince(seq))
	s.lock()
	s.graph = g
	s.mu.Unlock()
	log.Printf("trasy připravené za %s", time.Since(t0).Round(time.Millisecond))
}

type statsFile struct {
	Version string
	Seq     int64
	Built   int64
	Drift   int
	V       map[uint64]int64
	Names   []string
	Areas   []int64
	Rel     map[int64]relFile
	Keys    map[string]keyFile
	Pairs   map[[2]string][3]int32
	Allow   map[[2]string]bool
}
type relFile struct {
	At [6]uint32
	M  []string
	V  []int64
}
type keyFile struct {
	N   [3]int32
	HLL []byte
}

func (st *Stats) save(path string) error {
	st.mu.RLock()
	f := statsFile{Version: statsVersion(), Seq: st.seq, Built: st.built, Drift: st.drift, V: st.v, Names: st.names, Pairs: st.pairs, Allow: st.allow, Rel: map[int64]relFile{}, Keys: map[string]keyFile{}}
	defer st.mu.RUnlock()
	for _, a := range st.list[1:] {
		f.Areas = append(f.Areas, a.ID)
	}
	for id, r := range st.rel {
		x := relFile{At: r.at}
		for _, p := range r.parts {
			x.M, x.V = append(x.M, p.m), append(x.V, p.v)
		}
		f.Rel[id] = x
	}
	for k, v := range st.keys {
		x := keyFile{N: v.N}
		if v.hll != nil {
			x.HLL = v.hll[:]
		}
		f.Keys[k] = x
	}
	o, err := os.Create(path + ".new")
	if err != nil {
		return err
	}
	defer o.Close()
	w := bufio.NewWriterSize(o, 1<<20)
	if err = gob.NewEncoder(w).Encode(f); err != nil {
		return err
	}
	if err = w.Flush(); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}
func (s *Store) loadStats(path string) error {
	o, err := os.Open(path)
	if err != nil {
		return err
	}
	defer o.Close()
	var f statsFile
	if err = gob.NewDecoder(bufio.NewReaderSize(o, 1<<20)).Decode(&f); err != nil {
		return err
	}
	if !statsOK(f.Version) {
		return errors.New("uložené statistiky jsou z jiné verze programu")
	}
	s.wm.Lock()
	defer s.wm.Unlock()
	if !s.covers(f.Seq) {
		return errors.New("uložené statistiky nenavazují na záznam změn")
	}
	st := newStats(s)
	by := map[int64]*Admin{}
	for _, a := range st.list[1:] {
		by[a.ID] = a
	}
	if len(by) != len(f.Areas) {
		return errors.New("změnil se seznam území")
	}
	st.list, st.area = []*Admin{nil}, map[int64]uint32{}
	for _, id := range f.Areas {
		if by[id] == nil {
			return errors.New("změnil se seznam území")
		}
		st.area[id] = uint32(len(st.list))
		st.list = append(st.list, by[id])
	}
	st.v, st.names, st.pairs, st.allow, st.built, st.drift = f.V, f.Names, f.Pairs, f.Allow, f.Built, f.Drift
	for i, n := range f.Names {
		st.ids[n] = uint16(i)
	}
	for id, r := range f.Rel {
		x := relPart{at: r.At}
		for i := range r.M {
			x.parts = append(x.parts, part{r.M[i], r.V[i]})
		}
		st.rel[id] = x
	}
	for k, v := range f.Keys {
		x := &KeyStat{N: v.N}
		if len(v.HLL) == 256 {
			x.hll = (*[256]uint8)(v.HLL)
		}
		st.keys[k] = x
	}
	st.apply(s, s.changesSince(f.Seq))
	s.stats.Store(st)
	return nil
}

// snapshot uloží síť i statistiky k aktuální dávce.
func (s *Store) snapshot() {
	t0 := time.Now()
	s.wm.Lock()
	var n *Net
	if s.graph != nil {
		n = s.graph.net.Load()
	}
	seq, st := s.seq, s.stats.Load()
	if st != nil {
		if err := st.save(s.dir + "/stats.bin"); err != nil {
			log.Printf("statistiky se nepodařilo uložit: %v", err)
		}
	}
	s.wm.Unlock()
	if n != nil { // buňky se nemění, jen vyměňují, zápis proto nemusí nikoho zdržovat
		if err := n.save(s.dir+"/graph.bin", seq, s.dem != nil); err != nil {
			log.Printf("síť se nepodařilo uložit: %v", err)
		}
	}
	log.Printf("stav uložený k dávce %d za %s", seq, time.Since(t0).Round(time.Millisecond))
}
