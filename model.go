package main

import (
	"encoding/binary"
	"hash/fnv"
	"math"
)

// Souřadnice jsou celá čísla v 1e-7 stupně, stejně přesná jako v OSM.
type Pt struct{ Lat, Lon int32 }
type Box struct{ S, W, N, E int32 }
type Tag struct{ K, V string }
type Member struct {
	T    uint8
	ID   int64
	Role string
}

const (
	NODE uint8 = iota
	WAY
	REL
)

var typeName = [3]string{"node", "way", "relation"}

const noCoord = math.MinInt32 // uzel mimo stažený výřez
const tsBase = 1100000000

type Obj struct {
	T    uint8
	ID   int64
	Ver  int32
	TS   int64
	CS   int64
	Tags []Tag
	Pt   Pt
	Refs []int64
	Pts  []Pt
	Mem  []Member
	Box  Box
	D    *Derived // jen u prvků vytvořených příkazy make a convert
	dead bool     // jen v živé vrstvě: nahrazená verze
}

func okey(t uint8, id int64) uint64 { return uint64(t)<<62 | uint64(id)<<26 }
func (o *Obj) Key() uint64 {
	if o.T > REL {
		return okey(AREA, o.ID&(1<<36-1)) | 32
	}
	return okey(o.T, o.ID)
}
func (o *Obj) kind() string {
	if o.T > REL {
		return o.D.Kind
	}
	return typeName[o.T]
}

// authorOf dohledá jméno a číslo autora podle sady změn. Nastavuje se po otevření dat.
var authorOf = func(cs int64) (string, int64) { return "", 0 }

func (o *Obj) Get(k string) string {
	for i := range o.Tags {
		if o.Tags[i].K == k {
			return o.Tags[i].V
		}
	}
	return ""
}
func emptyBox() Box { return Box{math.MaxInt32, math.MaxInt32, math.MinInt32, math.MinInt32} }
func (b *Box) add(p Pt) {
	if p.Lat == noCoord {
		return
	}
	b.S, b.N = min(b.S, p.Lat), max(b.N, p.Lat)
	b.W, b.E = min(b.W, p.Lon), max(b.E, p.Lon)
}
func (b *Box) union(c Box) {
	if c.S > c.N {
		return
	}
	b.S, b.W, b.N, b.E = min(b.S, c.S), min(b.W, c.W), max(b.N, c.N), max(b.E, c.E)
}
func (b Box) hit(c Box) bool    { return b.S <= c.N && b.N >= c.S && b.W <= c.E && b.E >= c.W }
func (b Box) has(p Pt) bool     { return p.Lat >= b.S && p.Lat <= b.N && p.Lon >= b.W && p.Lon <= b.E }
func (b Box) covers(c Box) bool { return c.S >= b.S && c.N <= b.N && c.W >= b.W && c.E <= b.E }
func (b Box) empty() bool       { return b.S > b.N }
func (b Box) center() Pt {
	return Pt{int32((int64(b.S) + int64(b.N)) / 2), int32((int64(b.W) + int64(b.E)) / 2)}
}
func (o *Obj) fixBox() {
	switch o.T {
	case NODE:
		o.Box = Box{o.Pt.Lat, o.Pt.Lon, o.Pt.Lat, o.Pt.Lon}
	case WAY:
		o.Box = emptyBox()
		for _, p := range o.Pts {
			o.Box.add(p)
		}
	}
}

func term(parts ...string) uint64 { // 38bitový otisk výrazu, vždy se pak ověřuje proti objektu
	h := fnv.New64a()
	for i, p := range parts {
		if i > 0 {
			h.Write([]byte{0})
		}
		h.Write([]byte(p))
	}
	v := h.Sum64()
	return (v ^ v>>38) << 26
}

const ordMask = 1<<26 - 1

// ---- Hilbertova křivka: blízké objekty leží blízko i na disku. Velké objekty mají vlastní vrstvy.
func hilbert(p Pt) uint64 {
	x, y := (uint32(int64(p.Lon)+1800000000))>>4, (uint32(int64(p.Lat)+900000000))>>4
	var d uint64
	for s := uint32(1) << 27; s > 0; s >>= 1 {
		var rx, ry uint32
		if x&s > 0 {
			rx = 1
		}
		if y&s > 0 {
			ry = 1
		}
		d = d<<2 | uint64((3*rx)^ry)
		if ry == 0 {
			if rx == 1 {
				x, y = ^x, ^y
			}
			x, y = y, x
		}
	}
	return d
}
func sortKey(o *Obj) uint64 {
	b := o.Box
	if b.empty() {
		return 7 << 60
	}
	size, tier := max(int64(b.N)-int64(b.S), int64(b.E)-int64(b.W)), uint64(0)
	for _, lim := range []int64{30000, 300000, 3000000} {
		if size > lim {
			tier++
		}
	}
	return tier<<60 | hilbert(b.center())
}

// ---- Slovník řetězců
type Dict struct {
	Keys, Vals []string
	km, vm     map[string]uint32
}

func (d *Dict) index() {
	d.km, d.vm = make(map[string]uint32, len(d.Keys)), make(map[string]uint32, len(d.Vals))
	for i, s := range d.Keys {
		d.km[s] = uint32(i)
	}
	for i, s := range d.Vals {
		d.vm[s] = uint32(i)
	}
}

// ---- Binární zápis objektu. Číslo 0 ve slovníkovém odkazu znamená řetězec vložený přímo.
type enc struct{ b []byte }

func (e *enc) u(v uint64) { e.b = binary.AppendUvarint(e.b, v) }
func (e *enc) i(v int64)  { e.b = binary.AppendVarint(e.b, v) }
func (e *enc) s(s string, m map[string]uint32) {
	if i, ok := m[s]; ok {
		e.u(uint64(i) + 1)
		return
	}
	e.b = append(e.b, 0)
	e.u(uint64(len(s)))
	e.b = append(e.b, s...)
}

type dec struct {
	b []byte
	p int
}

func (d *dec) u() uint64 {
	if c := d.b[d.p]; c < 0x80 {
		d.p++
		return uint64(c)
	}
	var x uint64
	for s := uint(0); ; s += 7 {
		c := d.b[d.p]
		d.p++
		x |= uint64(c&0x7f) << s
		if c < 0x80 {
			return x
		}
	}
}
func (d *dec) i() int64 { u := d.u(); return int64(u>>1) ^ -int64(u&1) }

// str vrátí pořadí ve slovníku (+1), nebo vložené bajty.
func (d *dec) str() (uint32, []byte) {
	v := d.u()
	if v > 0 {
		return uint32(v), nil
	}
	n := int(d.u())
	s := d.b[d.p : d.p+n]
	d.p += n
	return 0, s
}
func pick(i uint32, raw []byte, list []string) string {
	if i > 0 {
		return list[i-1]
	}
	return string(raw)
}

var noDict = &Dict{}

func (o *Obj) encode(b []byte, d *Dict) []byte {
	e := enc{b}
	e.b = append(e.b, o.T)
	e.u(uint64(o.ID))
	switch o.T { // geometrie hned na začátku, prostorový filtr tak nemusí číst tagy
	case NODE:
		e.i(int64(o.Pt.Lat))
		e.i(int64(o.Pt.Lon))
	default:
		e.i(int64(o.Box.S))
		e.i(int64(o.Box.W))
		e.i(int64(o.Box.N) - int64(o.Box.S))
		e.i(int64(o.Box.E) - int64(o.Box.W))
	}
	e.u(uint64(len(o.Tags)))
	for _, t := range o.Tags {
		e.s(t.K, d.km)
		e.s(t.V, d.vm)
	}
	e.u(uint64(o.Ver))
	e.i(o.TS - tsBase)
	e.u(uint64(o.CS))
	switch o.T {
	case WAY:
		e.u(uint64(len(o.Refs)))
		var pr int64
		p := Pt{o.Box.S, o.Box.W}
		for i, r := range o.Refs {
			e.i(r - pr)
			pr = r
			q := o.Pts[i]
			e.i(int64(q.Lat) - int64(p.Lat))
			e.i(int64(q.Lon) - int64(p.Lon))
			p = q
		}
	case REL:
		e.u(uint64(len(o.Mem)))
		var pr int64
		for _, m := range o.Mem {
			e.b = append(e.b, m.T)
			e.i(m.ID - pr)
			pr = m.ID
			e.s(m.Role, d.vm)
		}
	}
	return e.b
}
func (r *dec) head(o *Obj) {
	o.T = r.b[r.p]
	r.p++
	o.ID = int64(r.u())
	if o.T == NODE {
		o.Pt = Pt{int32(r.i()), int32(r.i())}
		o.Box = Box{o.Pt.Lat, o.Pt.Lon, o.Pt.Lat, o.Pt.Lon}
	} else {
		s, w := r.i(), r.i()
		n, e := s+r.i(), w+r.i()
		o.Box = Box{int32(s), int32(w), int32(n), int32(e)}
	}
}

// decodeTags rozbalí jen hlavičku, tagy a metadata. Body cest a členy relací vynechá.
func decodeTags(b []byte, d *Dict) *Obj {
	o, r := &Obj{}, dec{b: b}
	r.head(o)
	if n := int(r.u()); n > 0 {
		o.Tags = make([]Tag, n)
		for i := range o.Tags {
			k, kr := r.str()
			v, vr := r.str()
			o.Tags[i] = Tag{pick(k, kr, d.Keys), pick(v, vr, d.Vals)}
		}
	}
	o.Ver, o.TS = int32(r.u()), r.i()+tsBase
	o.CS = int64(r.u())
	return o
}
func decode(b []byte, d *Dict) *Obj {
	o, r := &Obj{}, dec{b: b}
	r.head(o)
	if n := int(r.u()); n > 0 {
		o.Tags = make([]Tag, n)
		for i := range o.Tags {
			k, kr := r.str()
			v, vr := r.str()
			o.Tags[i] = Tag{pick(k, kr, d.Keys), pick(v, vr, d.Vals)}
		}
	}
	o.Ver, o.TS = int32(r.u()), r.i()+tsBase
	o.CS = int64(r.u())
	switch o.T {
	case WAY:
		n := int(r.u())
		o.Refs, o.Pts = make([]int64, n), make([]Pt, n)
		var pr int64
		la, lo := int64(o.Box.S), int64(o.Box.W)
		for i := 0; i < n; i++ {
			pr += r.i()
			la += r.i()
			lo += r.i()
			o.Refs[i], o.Pts[i] = pr, Pt{int32(la), int32(lo)}
		}
	case REL:
		n := int(r.u())
		o.Mem = make([]Member, n)
		var pr int64
		for i := range o.Mem {
			t := r.b[r.p]
			r.p++
			pr += r.i()
			v, vr := r.str()
			o.Mem[i] = Member{t, pr, pick(v, vr, d.Vals)}
		}
	}
	return o
}
