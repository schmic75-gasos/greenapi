package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"os"
	"slices"
	"sort"
	"syscall"
	"unsafe"
)

// ---- Jediný typ indexu v celém systému: seřazená posloupnost uint64 (výraz | pořadí objektu)
// uložená po blocích rozdílů. Slouží tagům, textu, ID i členství v relacích.
const seqBlock = 128

type SeqWriter struct {
	f          *bufio.Writer
	file       *os.File
	path       string
	first, off []uint64
	buf        []byte
	prev, pos  uint64
	n          int
}

func newSeqWriter(path string) (*SeqWriter, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &SeqWriter{f: bufio.NewWriterSize(f, 1<<20), file: f, path: path}, nil
}
func (w *SeqWriter) Add(v uint64) {
	if w.n > 0 && v == w.prev {
		return
	}
	if w.n%seqBlock == 0 {
		w.first, w.off = append(w.first, v), append(w.off, w.pos)
	} else {
		w.buf = binary.AppendUvarint(w.buf[:0], v-w.prev)
		w.f.Write(w.buf)
		w.pos += uint64(len(w.buf))
	}
	w.prev = v
	w.n++
}
func (w *SeqWriter) Close() error {
	w.off = append(w.off, w.pos)
	if err := w.f.Flush(); err != nil {
		return err
	}
	if err := w.file.Close(); err != nil {
		return err
	}
	return writeU64(w.path+".idx", append(append([]uint64{uint64(w.n)}, w.first...), w.off...))
}

type Seq struct {
	data       []byte
	first, off []uint64
	N          int
}

func openSeq(path string) (s *Seq, err error) {
	s = &Seq{}
	if s.data, err = mmap(path); err != nil {
		return
	}
	raw, err := mmap(path + ".idx")
	if err != nil {
		return nil, err
	}
	a := asU64(raw)
	k := (len(a) - 2) / 2
	s.N, s.first, s.off = int(a[0]), a[1:1+k], a[1+k:]
	return
}

type Cursor struct {
	s         *Seq
	blk, i, p int
	cur       uint64
	ok        bool
}

func (c *Cursor) load(b int) bool {
	if b >= len(c.s.first) {
		c.ok = false
		return false
	}
	c.blk, c.i, c.p, c.cur, c.ok = b, 0, int(c.s.off[b]), c.s.first[b], true
	return true
}
func (c *Cursor) next() bool {
	c.i++
	if c.i >= seqBlock || c.blk*seqBlock+c.i >= c.s.N {
		return c.load(c.blk + 1)
	}
	d := c.s.data
	var x uint64
	for s := uint(0); ; s += 7 {
		b := d[c.p]
		c.p++
		x |= uint64(b&0x7f) << s
		if b < 0x80 {
			break
		}
	}
	c.cur += x
	return true
}

// seek se posune na první hodnotu >= v. Volá se s rostoucími hodnotami.
func (c *Cursor) seek(v uint64) bool {
	if c.ok && c.cur >= v {
		return true
	}
	f := c.s.first
	if !c.ok || (c.blk+1 < len(f) && f[c.blk+1] <= v) {
		lo, step := 0, 1
		if c.ok {
			lo = c.blk
		}
		hi := lo
		for hi < len(f) && f[hi] <= v {
			lo = hi
			hi += step
			step *= 2
		}
		hi = min(hi, len(f))
		lo += sort.Search(hi-lo, func(i int) bool { return f[lo+i] > v }) - 1
		if !c.load(max(lo, 0)) {
			return false
		}
	}
	for c.cur < v {
		if !c.next() {
			return false
		}
	}
	return true
}
func (s *Seq) cursor() *Cursor { return &Cursor{s: s} }

// est odhadne počet hodnot v rozsahu bez čtení dat.
func (s *Seq) est(lo, hi uint64) int {
	a := sort.Search(len(s.first), func(i int) bool { return s.first[i] > lo })
	b := sort.Search(len(s.first), func(i int) bool { return s.first[i] > hi })
	if b > a {
		return (b - a) * seqBlock
	}
	c, n := s.cursor(), 0
	for ok := c.seek(lo); ok && c.cur < hi; ok = c.next() {
		n++
	}
	return n
}

// ---- Třídění čísel většího objemu, než je paměť
type U64Sorter struct {
	dir  string
	buf  []uint64
	runs []string
	tag  string
}

func newU64Sorter(dir, tag string, mem int) *U64Sorter {
	return &U64Sorter{dir: dir, tag: tag, buf: make([]uint64, 0, mem/8)}
}
func (s *U64Sorter) Add(v uint64) {
	if len(s.buf) == cap(s.buf) {
		s.spill()
	}
	s.buf = append(s.buf, v)
}
func (s *U64Sorter) spill() {
	slices.Sort(s.buf)
	p := fmt.Sprintf("%s/%s.%d.tmp", s.dir, s.tag, len(s.runs))
	must(writeU64(p, s.buf))
	s.runs, s.buf = append(s.runs, p), s.buf[:0]
}
func (s *U64Sorter) Each(fn func(uint64)) {
	if len(s.runs) == 0 {
		slices.Sort(s.buf)
		for _, v := range s.buf {
			fn(v)
		}
		return
	}
	if len(s.buf) > 0 {
		s.spill()
	}
	s.buf = nil
	var h heap
	lists := make([][]uint64, len(s.runs))
	maps := make([][]byte, len(s.runs))
	for i, p := range s.runs {
		m, err := mmap(p)
		must(err)
		maps[i], lists[i] = m, asU64(m)
		h.push(hitem{lists[i][0], uint32(i)})
		lists[i] = lists[i][1:]
	}
	for len(h) > 0 {
		t := h[0]
		fn(t.k)
		if l := lists[t.v]; len(l) > 0 {
			h[0].k = l[0]
			lists[t.v] = l[1:]
			h.down(0)
		} else {
			h.pop()
		}
	}
	for i, p := range s.runs {
		syscall.Munmap(maps[i])
		os.Remove(p)
	}
}

// ---- Halda sdílená tříděním i hledáním tras
type hitem struct {
	k uint64
	v uint32
}
type heap []hitem

func (h *heap) push(x hitem) {
	*h = append(*h, x)
	a, i := *h, len(*h)-1
	for i > 0 {
		p := (i - 1) / 4
		if a[p].k <= x.k {
			break
		}
		a[i] = a[p]
		i = p
	}
	a[i] = x
}
func (h *heap) pop() hitem {
	a := *h
	t, n := a[0], len(a)-1
	a[0] = a[n]
	*h = a[:n]
	if n > 1 {
		h.down(0)
	}
	return t
}
func (h *heap) down(i int) {
	a := *h
	x, n := a[i], len(a)
	for {
		c := 4*i + 1
		if c >= n {
			break
		}
		m := c
		for j := c + 1; j < min(c+4, n); j++ {
			if a[j].k < a[m].k {
				m = j
			}
		}
		if a[m].k >= x.k {
			break
		}
		a[i] = a[m]
		i = m
	}
	a[i] = x
}

// ---- Pomůcky pro soubory
func must(err error) {
	if err != nil {
		panic(err)
	}
}
func mmap(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return nil, err
	}
	return syscall.Mmap(int(f.Fd()), 0, int(st.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
}
func asU64(b []byte) []uint64 {
	if len(b) == 0 {
		return nil
	}
	return unsafe.Slice((*uint64)(unsafe.Pointer(&b[0])), len(b)/8)
}
func sliceBytes[T any](a []T) []byte {
	if len(a) == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(&a[0])), len(a)*int(unsafe.Sizeof(a[0])))
}
func fromBytes[T any](b []byte) []T {
	if len(b) == 0 {
		return nil
	}
	var t T
	return unsafe.Slice((*T)(unsafe.Pointer(&b[0])), len(b)/int(unsafe.Sizeof(t)))
}
func writeU64(path string, a []uint64) error { return os.WriteFile(path, sliceBytes(a), 0o644) }
