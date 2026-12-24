package main

import (
	"bytes"
	"errors"
	"log"
	"os"
	"regexp"
	"regexp/syntax"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Store = neměnný segment + živá vrstva posledních změn v paměti.
type Store struct {
	mu         sync.RWMutex
	wm         sync.Mutex // drží ho jediný zapisovatel (dávka změn nebo výměna segmentu)
	dir        string
	seg        *Segment
	dead       []uint64        // objekty segmentu nahrazené novější verzí
	delta      map[uint64]*Obj // nil = smazáno
	nloc       map[int64]Pt
	dterm      map[uint64][]*Obj
	grid       map[[2]int32][]*Obj
	big        []*Obj
	adm        *Admins
	seq        int64
	time       int64
	hist       *History
	polys      sync.Map
	graph      *Graph
	gen        int64
	paused     atomic.Bool // předání provozu: tento proces už nezapisuje
	compacting atomic.Bool
	followMu   sync.Mutex
	waiting    atomic.Bool // zapisovatel čeká, stavba grafu mu uhne
	region     *Poly
	segMu      sync.RWMutex // čtení: někdo prochází segment bez zámku dat, zápis: výměna segmentu
	stats      atomic.Pointer[Stats]
	trend      []Trend
	trendMu    sync.RWMutex
	contrib    *Contrib
	users      atomic.Pointer[Users]

	upd atomic.Pointer[Update]

	dem       *DEM
	transit   atomic.Pointer[Transit]
	quick     atomic.Pointer[QuickIndex]
	cond      atomic.Pointer[CondIndex]
	regionTry time.Time
	seg0seq   int64 // dávka, ve které byl program spuštěn
}

var errTooBig = errors.New("výsledek je příliš velký, zmenši oblast nebo přidej filtr")
var errTimeout = errors.New("dotaz překročil časový limit")

func openStore(data string) (*Store, error) {
	dirs := segDirs(data)
	if len(dirs) == 0 {
		return nil, errors.New("v " + data + " není žádný segment, spusť import")
	}
	seg, err := openSegment(dirs[len(dirs)-1])
	if err != nil {
		return nil, err
	}
	for _, d := range dirs[:len(dirs)-1] {
		os.RemoveAll(d)
	}
	s := &Store{dir: data, seg: seg, seq: seg.Meta.Seq, time: seg.Meta.Time}
	s.reset()
	if s.hist, err = openHistory(data); err != nil {
		return nil, err
	}
	if s.hist.lastSeq > 0 && s.hist.lastSeq < s.seq {
		return nil, errors.New("historie je starší než segment")
	}
	n := 0
	err = s.hist.since(seg.Meta.Seq, func(e HEntry, _, now *Obj) {
		s.install(e.Key, now, e.Key>>62 == uint64(NODE))
		n++
	})
	if err != nil {
		return nil, err
	}
	if s.hist.lastSeq > 0 {
		s.seq, s.time = s.hist.lastSeq, s.hist.lastTime
	}
	if n > 0 {
		log.Printf("z historie obnoveno %d změn", n)
	}
	if s.contrib, err = openContrib(data); err != nil {
		return nil, err
	}
	s.dem = openDEM(data)
	authorOf = func(cs int64) (string, int64) { n := s.user(cs); return n, s.uid(n) }
	s.seg0seq = s.seq

	s.loadAdmins()
	return s, nil
}
func (s *Store) reset() {
	s.dead = make([]uint64, s.seg.Meta.Objects/64+1)
	s.delta, s.nloc = map[uint64]*Obj{}, map[int64]Pt{}
	s.dterm, s.grid, s.big = map[uint64][]*Obj{}, map[[2]int32][]*Obj{}, nil
}
func (s *Store) loadAdmins() {
	var rels []*Obj
	s.Scan(&Scan{Types: 1 << REL, Filters: []*Filter{{K: "boundary", Op: "=", V: "administrative"}}}, func(h *Hit) bool {
		if o := h.Obj(); isAdmin(o) > 0 {
			rels = append(rels, o)
		}
		return true
	})
	s.adm = newAdmins(rels, func(id int64) []Pt {
		if o := s.Get(WAY, id); o != nil {
			return o.Pts
		}
		return nil
	})
}

// install zapíše novou verzi objektu do živé vrstvy. Volat jen pod zámkem (nebo při startu).
func (s *Store) install(key uint64, o *Obj, node bool) {
	if old := s.delta[key]; old != nil {
		old.dead = true
	} else if ord := s.seg.find(key); ord >= 0 {
		s.dead[ord/64] |= 1 << (ord % 64)
	}
	if node {
		id := int64(key << 2 >> 28)
		if o != nil {
			s.nloc[id] = o.Pt
		} else {
			s.nloc[id] = Pt{noCoord, 0}
		}
	}
	if o != nil && o.T == NODE && len(o.Tags) == 0 {
		s.delta[key] = nil // netagované uzly žijí jen v nloc a v geometrii cest
		return
	}
	s.delta[key] = o
	if o == nil {
		return
	}
	objTerms(o, func(p Pt) string {
		if s.adm != nil {
			return s.adm.city(p)
		}
		return ""
	}, func(t uint64) { s.dterm[t] = append(s.dterm[t], o) }, nil)
	if o.Box.empty() {
		return
	}
	if cells := (int64(o.Box.N)/gridSize - int64(o.Box.S)/gridSize + 1) * (int64(o.Box.E)/gridSize - int64(o.Box.W)/gridSize + 1); cells > 16 {
		s.big = append(s.big, o)
	} else {
		cellsOf(o.Box, gridSize, func(c [2]int32) { s.grid[c] = append(s.grid[c], o) })
	}
}

func (s *Store) Get(t uint8, id int64) *Obj {
	k := okey(t, id)
	if o, ok := s.delta[k]; ok {
		return o
	}
	if ord := s.seg.find(k); ord >= 0 {
		return s.seg.get(ord)
	}
	return nil
}

// Node vrátí i netagovaný uzel.
func (s *Store) Node(id int64, nc *NodeCursor) *Obj {
	if o := s.Get(NODE, id); o != nil {
		return o
	}
	if p := s.loc(id, nc); p.Lat != noCoord {
		o := &Obj{ID: id, Pt: p}
		o.fixBox()
		return o
	}
	return nil
}
func (s *Store) loc(id int64, nc *NodeCursor) Pt {
	if p, ok := s.nloc[id]; ok {
		return p
	}
	return nc.get(id)
}

// ---- Filtry tagů, vyhodnocované přímo nad bajty bez rozbalení objektu
type Filter struct {
	K, Op, V string // "", "=", "!=", "~", "!~", "!"
	Fold     bool
	KeyRe    *regexp.Regexp
	re       *regexp.Regexp
	alts     []string // ^(a|b)$ se převede na přesné hodnoty a jde přes index
	seg      *Segment
	ki, vi   uint32
	memo     map[uint32]bool
}

func (f *Filter) compile(s *Segment) (err error) {
	if f.Op == "~" || f.Op == "!~" {
		p := f.V
		if f.Fold {
			p = "(?i)" + p
		}
		if f.re == nil {
			if f.re, err = regexp.Compile(p); err != nil {
				return errors.New("neplatný regulární výraz: " + f.V)
			}
			if f.Op == "~" && !f.Fold && f.KeyRe == nil {
				f.alts = literals(f.V)
			}
		}
	}
	f.seg, f.ki, f.vi, f.memo = s, 0, 0, map[uint32]bool{}
	if i, ok := s.dict.km[f.K]; ok {
		f.ki = i + 1
	}
	if i, ok := s.dict.vm[f.V]; ok {
		f.vi = i + 1
	}
	return
}

// literals rozloží ^(a|b|c)$ na seznam hodnot, jinak vrátí nil.
func literals(p string) (out []string) {
	if !strings.HasPrefix(p, "^") || !strings.HasSuffix(p, "$") {
		return nil
	}
	body := p[1 : len(p)-1]
	if strings.HasPrefix(body, "(") && strings.HasSuffix(body, ")") {
		body = body[1 : len(body)-1]
	} else if strings.Contains(body, "|") {
		return nil
	}
	if _, err := syntax.Parse(body, syntax.Perl); err != nil {
		return nil
	}
	for _, a := range strings.Split(body, "|") {
		if a == "" || regexp.QuoteMeta(a) != a {
			return nil
		}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return
}
func (f *Filter) val(v string) bool {
	switch f.Op {
	case "=":
		return v == f.V
	case "!=":
		return v != f.V
	case "~":
		return f.re.MatchString(v)
	case "!~":
		return !f.re.MatchString(v)
	}
	return f.Op == ""
}
func (f *Filter) negative() bool { return f.Op == "!=" || f.Op == "!~" || f.Op == "!" }
func (f *Filter) matchTags(tags []Tag) bool {
	if f.KeyRe != nil {
		for _, t := range tags {
			if f.KeyRe.MatchString(t.K) && f.val(t.V) {
				return true
			}
		}
		return false
	}
	for _, t := range tags {
		if t.K == f.K {
			return f.Op != "!" && f.val(t.V)
		}
	}
	return f.negative()
}
func matchRaw(fs []*Filter, d dec, dict *Dict) bool {
	var seen, ok uint64
	for n := int(d.u()); n > 0; n-- {
		k, kr := d.str()
		v, vr := d.str()
		for i, f := range fs {
			bit := uint64(1) << i
			if f.KeyRe != nil {
				if ok&bit == 0 && f.KeyRe.MatchString(pick(k, kr, dict.Keys)) && f.val(pick(v, vr, dict.Vals)) {
					ok |= bit
				}
				continue
			}
			if k > 0 && k != f.ki || k == 0 && string(kr) != f.K {
				continue
			}
			seen |= bit
			m := false
			switch {
			case f.Op == "":
				m = true
			case f.Op == "!":
			case v > 0 && f.Op == "=":
				m = v == f.vi
			case v > 0 && f.Op == "!=":
				m = v != f.vi
			case v > 0:
				var hit bool
				if m, hit = f.memo[v]; !hit {
					m = f.val(dict.Vals[v-1])
					f.memo[v] = m
				}
			default:
				m = f.val(string(vr))
			}
			if !m {
				return false
			}
			ok |= bit
		}
	}
	for i, f := range fs {
		if bit := uint64(1) << i; ok&bit == 0 && !(seen&bit == 0 && f.KeyRe == nil && f.negative()) {
			return false
		}
	}
	return true
}

// ---- Průchod: spojuje prostor, tagy a typ v jednom běhu přes seřazený index
type Scan struct {
	Types    uint8 // bitová maska
	Box      *Box
	Filters  []*Filter
	Terms    []uint64          // další povinné výrazy (hledání textu)
	Raw      func([]byte) bool // rychlé vyřazení nad bajty, bez rozbalení
	Past     map[uint64]*Obj
	Deadline time.Time
	Examined int
}
type Hit struct {
	T    uint8
	ID   int64
	Box  Box
	o    *Obj
	raw  []byte
	dict *Dict
}

func (h *Hit) Key() uint64 { return okey(h.T, h.ID) }
func (h *Hit) Obj() *Obj {
	if h.o == nil {
		h.o = decode(h.raw, h.dict)
	}
	return h.o
}

// Light vrátí objekt jen s tagy, bez bodů a členů. Na řazení stačí a je výrazně levnější.
func (h *Hit) Light() *Obj {
	if h.o != nil {
		return h.o
	}
	return decodeTags(h.raw, h.dict)
}

// Later vrátí funkci, která celý objekt rozbalí až později. Bajty segmentu se kopírují,
// protože čtečka svůj buffer znovu používá.
func (h *Hit) Later() func() *Obj {
	if o := h.o; o != nil {
		return func() *Obj { return o }
	}
	raw, d := bytes.Clone(h.raw), h.dict
	return func() *Obj { return decode(raw, d) }
}

func (s *Store) Scan(q *Scan, fn func(*Hit) bool) error {
	for _, f := range q.Filters {
		if err := f.compile(s.seg); err != nil {
			return err
		}
	}
	if len(q.Filters) > 60 {
		return errors.New("příliš mnoho filtrů")
	}
	lists := [][]uint64{slices.Clone(q.Terms)}
	for _, f := range q.Filters {
		if f.KeyRe != nil || f.negative() {
			continue
		}
		var alt []uint64
		switch {
		case f.Op == "=":
			alt = []uint64{term("k", f.K, f.V)}
		case len(f.alts) > 0 && len(f.alts)*len(lists) <= 64:
			for _, a := range f.alts {
				alt = append(alt, term("k", f.K, a))
			}
		default:
			alt = []uint64{term("k", f.K)}
		}
		var next [][]uint64
		for _, l := range lists {
			for _, a := range alt {
				next = append(next, append(slices.Clone(l), a))
			}
		}
		lists = next
	}
	stop := false
	emit := func(h *Hit) bool {
		if !fn(h) {
			stop = true
		}
		return !stop
	}
	var rg [][2]int
	if q.Box != nil {
		rg = s.seg.ranges(*q.Box)
	} else {
		rg = [][2]int{{0, s.seg.Meta.Objects}}
	}
	rd := s.seg.reader()
	var err error
	visit := func(ord int) bool {
		if q.Examined++; q.Examined&1023 == 0 && !q.Deadline.IsZero() && time.Now().After(q.Deadline) {
			err = errTimeout
			return false
		}
		if s.dead[ord/64]>>(ord%64)&1 == 1 {
			return true
		}
		raw := rd.at(ord)
		if q.Types>>raw[0]&1 == 0 || q.Raw != nil && !q.Raw(raw) {
			return true
		}
		d := dec{b: raw}
		var o Obj
		d.head(&o)
		if q.Box != nil && !q.Box.hit(o.Box) || !matchRaw(q.Filters, d, s.seg.dict) {
			return true
		}
		if q.Past != nil {
			if _, ok := q.Past[okey(o.T, o.ID)]; ok {
				return true
			}
		}
		return emit(&Hit{T: o.T, ID: o.ID, Box: o.Box, raw: raw, dict: s.seg.dict})
	}
	for _, ts := range lists {
		if err != nil || stop {
			break
		}
		if len(ts) == 0 {
			for _, r := range rg {
				for o := r[0]; o < r[1]; o++ {
					if !visit(o) {
						return err
					}
				}
			}
		} else if !s.intersect(ts, rg, visit) {
			return err
		}
		s.scanDelta(q, ts, emit)
	}
	if err == nil && !stop && q.Past != nil {
		for _, o := range q.Past {
			if o != nil && q.Types>>o.T&1 == 1 && (o.T != NODE || len(o.Tags) > 0) && (q.Box == nil || q.Box.hit(o.Box)) && matchAll(q.Filters, o) {
				if !emit(&Hit{T: o.T, ID: o.ID, Box: o.Box, o: o}) {
					break
				}
			}
		}
	}
	return err
}
func matchAll(fs []*Filter, o *Obj) bool {
	for _, f := range fs {
		if !f.matchTags(o.Tags) {
			return false
		}
	}
	return true
}

// intersect přeskakuje mezi seznamy: každý kurzor skočí rovnou na místo, kde může být další shoda.
func (s *Store) intersect(ts []uint64, rg [][2]int, visit func(int) bool) bool {
	sq := s.seg.terms
	if len(ts) > 1 {
		ts = slices.Compact(slices.Sorted(slices.Values(ts)))
		n := map[uint64]int{}
		for _, t := range ts {
			n[t] = sq.est(t, t|ordMask)
		}
		sort.Slice(ts, func(i, j int) bool { return n[ts[i]] < n[ts[j]] })
	}
	cs := make([]*Cursor, len(ts))
	for i := range cs {
		cs[i] = sq.cursor()
	}
	for _, r := range rg {
		ord, end := uint64(r[0]), uint64(r[1])
	next:
		for {
			for i, c := range cs {
				if !c.seek(ts[i]|ord) || c.cur >= ts[i]|end {
					if c.ok && c.cur&^ordMask == ts[i] {
						break next // další shoda je až v jiném úseku
					}
					return true // některý seznam skončil
				}
				if o := c.cur & ordMask; o > ord {
					ord = o
					if i > 0 {
						continue next
					}
				}
			}
			if !visit(int(ord)) {
				return false
			}
			ord++
			if ord >= end {
				break
			}
		}
	}
	return true
}
func (s *Store) scanDelta(q *Scan, ts []uint64, emit func(*Hit) bool) {
	if len(s.delta) == 0 {
		return
	}
	try := func(o *Obj) bool {
		if o == nil || o.dead || q.Types>>o.T&1 == 0 || q.Box != nil && !q.Box.hit(o.Box) || !matchAll(q.Filters, o) {
			return true
		}
		if q.Past != nil {
			if _, ok := q.Past[o.Key()]; ok {
				return true
			}
		}
		return emit(&Hit{T: o.T, ID: o.ID, Box: o.Box, o: o})
	}
	if len(ts) > 0 {
		best := s.dterm[ts[0]]
		for _, t := range ts[1:] {
			if l := s.dterm[t]; len(l) < len(best) {
				best = l
			}
		}
		var seen map[*Obj]bool
		if len(best) > 1 {
			seen = make(map[*Obj]bool, len(best))
		}
	cand:
		for _, o := range best {
			if seen[o] {
				continue
			}
			if seen != nil {
				seen[o] = true
			}
			for _, t := range q.Terms {
				if !slices.Contains(s.dterm[t], o) {
					continue cand
				}
			}
			if !try(o) {
				return
			}
		}
		return
	}
	if q.Box != nil && (int64(q.Box.N)-int64(q.Box.S))/gridSize*((int64(q.Box.E)-int64(q.Box.W))/gridSize) < 400 {
		seen, ok := map[*Obj]bool{}, true
		each := func(l []*Obj) {
			for _, o := range l {
				if ok && !seen[o] {
					seen[o] = true
					ok = try(o)
				}
			}
		}
		cellsOf(*q.Box, gridSize, func(c [2]int32) { each(s.grid[c]) })
		each(s.big)
		return
	}
	for _, o := range s.delta {
		if !try(o) {
			return
		}
	}
}

// rawHasRef hledá uzel v zakódované cestě bez jejího rozbalení.
func rawHasRef(b []byte, id int64) bool {
	d := dec{b: b, p: 1}
	d.u()
	for i := 0; i < 4; i++ {
		d.u()
	}
	for n := 2 * int(d.u()); n > 0; n-- {
		d.str()
	}
	d.u()
	d.u()
	d.u()
	var r int64
	for n := int(d.u()); n > 0; n-- {
		if r += d.i(); r == id {
			return true
		}
		d.u()
		d.u()
	}
	return false
}

// parents najde cesty a relace, do kterých objekt patří.
func (s *Store) parentWays(id int64, at Pt, fn func(*Obj)) {
	b := Box{at.Lat, at.Lon, at.Lat, at.Lon}
	s.Scan(&Scan{Types: 1 << WAY, Box: &b}, func(h *Hit) bool {
		if h.raw == nil || rawHasRef(h.raw, id) {
			if o := h.Obj(); slices.Contains(o.Refs, id) {
				fn(o)
			}
		}
		return true
	})
}
func (s *Store) parentRels(t uint8, id int64, fn func(*Obj)) {
	k := okey(t, id)
	c := s.seg.member.cursor()
	for ok := c.seek(k); ok && c.cur&^ordMask == k; ok = c.next() {
		if ord := int(c.cur & ordMask); s.dead[ord/64]>>(ord%64)&1 == 0 {
			fn(s.seg.get(ord))
		}
	}
	for dk, o := range s.deltaRels() {
		_ = dk
		for _, m := range o.Mem {
			if m.T == t && m.ID == id {
				fn(o)
				break
			}
		}
	}
}
func (s *Store) deltaRels() map[uint64]*Obj {
	out := map[uint64]*Obj{}
	for _, o := range s.dterm[term("k", "type")] {
		if o.T == REL && !o.dead {
			out[o.Key()] = o
		}
	}
	return out
}

// lines vrátí geometrii objektu jako čáry (u relace čáry členů).
func (s *Store) lines(o *Obj) [][]Pt {
	switch o.T {
	case NODE:
		return [][]Pt{{o.Pt}}
	case WAY:
		return [][]Pt{o.Pts}
	}
	var out [][]Pt
	for _, m := range o.Mem {
		if m.T == WAY && m.Role != "subarea" {
			if w := s.Get(WAY, m.ID); w != nil {
				out = append(out, w.Pts)
			}
		}
	}
	return out
}

type polyEntry struct {
	p   *Poly
	gen int64
}

func (s *Store) poly(o *Obj) *Poly {
	if v, ok := s.polys.Load(o.Key()); ok && v.(polyEntry).gen == s.gen {
		return v.(polyEntry).p
	}
	p := newPoly(s.lines(o))
	s.polys.Store(o.Key(), polyEntry{p, s.gen})
	return p
}

// lock získá zápis tak, aby nezdržel čtenáře: nejdřív zkouší volnou chvíli.
func (s *Store) lock() {
	s.waiting.Store(true)
	defer s.waiting.Store(false)
	// Dlouhý dotaz (až 180 s) drží čtení. Kdyby zápis čekal přes Lock, zablokoval by i všechny nové čtenáře.
	for end := time.Now().Add(4 * time.Minute); time.Now().Before(end); {
		if s.mu.TryLock() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	s.mu.Lock()
}

// compact sloučí segment s živou vrstvou lineárním průchodem. Změny mezitím běží dál.
func (s *Store) compact() error {
	t0 := time.Now()
	s.mu.RLock()
	old, seq, ts, adm := s.seg, s.seq, s.time, s.adm
	snap, nsnap := make(map[uint64]*Obj, len(s.delta)), make(map[int64]Pt, len(s.nloc))
	var add []*Obj
	for k, o := range s.delta {
		snap[k] = o
		if o != nil {
			add = append(add, o)
		}
	}
	for k, p := range s.nloc {
		nsnap[k] = p
	}
	s.mu.RUnlock()
	if len(snap)+len(nsnap) == 0 {
		return nil
	}
	dir := s.dir + "/seg-" + itoa(max(time.Now().Unix(), old.Meta.Built+1))
	keys := make(map[*Obj]uint64, len(add))
	for _, o := range add {
		keys[o] = sortKey(o)
	}
	sort.Slice(add, func(i, j int) bool { return keys[add[i]] < keys[add[j]] })
	w := newSegWriter(dir, old.dict, adm.city, 64<<20)
	rd, i := old.reader(), 0
	for ord := 0; ord < old.Meta.Objects; ord++ {
		o := decode(rd.at(ord), old.dict)
		if _, ok := snap[o.Key()]; ok {
			continue
		}
		for k := sortKey(o); i < len(add) && keys[add[i]] <= k; i++ {
			w.Add(add[i])
		}
		w.Add(o)
	}
	for ; i < len(add); i++ {
		w.Add(add[i])
	}
	ids := make([]int64, 0, len(nsnap))
	for id := range nsnap {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	nw, nc, j := newNodeWriter(dir+"/node"), old.nodes.cursor(), 0
	put := func(id int64) {
		if p := nsnap[id]; p.Lat != noCoord {
			nw.Add(id, p)
		}
	}
	for b := range old.nodes.first {
		nc.load(b)
		for x := 0; x < nc.n; x++ {
			id := nc.id[x]
			for ; j < len(ids) && ids[j] < id; j++ {
				put(ids[j])
			}
			if _, ok := nsnap[id]; !ok {
				nw.Add(id, nc.p[x])
			}
		}
	}
	for ; j < len(ids); j++ {
		put(ids[j])
	}
	nw.Close()
	m := old.Meta
	m.Seq, m.Time, m.Built, m.Nodes = seq, ts, time.Now().Unix(), nw.n
	w.Close(m)
	seg, err := openSegment(dir)
	if err != nil {
		return err
	}
	s.segMu.Lock()
	defer s.segMu.Unlock()
	s.wm.Lock()
	defer s.wm.Unlock()
	s.lock()
	defer s.mu.Unlock()
	delta, nloc := s.delta, s.nloc
	s.seg = seg
	s.reset()
	for k, o := range delta {
		if p, ok := snap[k]; !ok || p != o {
			s.install(k, o, false)
		}
	}
	for id, p := range nloc {
		if q, ok := nsnap[id]; !ok || q != p {
			s.nloc[id] = p
		}
	}
	for _, b := range [][]byte{old.obj, old.terms.data, old.ids.data, old.member.data, old.nodes.data} {
		if len(b) > 0 {
			syscall.Munmap(b)
		}
	}
	os.RemoveAll(old.dir)
	log.Printf("sloučeno %d změn za %s, zbývá %d", len(snap), time.Since(t0).Round(time.Second), len(s.delta))
	return nil
}
