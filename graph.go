package main

import (
	"log"
	"math"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Graf silnic je rozdělený do buněk pevnými řezy. Každá buňka má předpočítané průchody mezi svými okraji
// a je odvozená jen z cest, které ji protínají. Změna silnice proto přepočítá jednu buňku a její nadřazené.
const levels3 = 3
const localBits = 12

var shift = [levels3 + 1]uint{0, 0, 3, 6} // buňka úrovně l = číslo listu >> shift[l]

type Edge struct {
	To, Len  uint32 // Len v decimetrech
	F, B     Speeds
	Way      uint16
	I, J     uint16
	Up, Down uint8 // stoupání a klesání v metrech
}
type crossRef struct {
	edge uint32
	node int64
	pt   Pt
}
type Leaf struct {
	ids   []int64 // seřazené ID uzlů, za nimi kopie kvůli zákazům odbočení
	plain int
	pts   []Pt
	first []uint32
	edges []Edge
	ways  []int64
	cross []crossRef
	attr  []WayAttr // vlastnosti cest pro volitelné parametry tras
}

// WayAttr má pevnou velikost, ukládá se přímo na disk.
type WayAttr struct {
	Flags                        uint32
	Height, Width, Weight, Axle  uint8 // v decimetrech a půltunách, 0 = bez omezení
	Length, Class, Smooth, Lanes uint8
	SAC, Vis, MTB, Inc           uint8 // obtížnost stezky, viditelnost, mtb:scale (1 = 0), sklon v % (0 = neuvedeno)
}
type Cell struct {
	v []uint32
	d [3][]uint32
}
type Net struct {
	axis   []bool // true = řez podle šířky
	cut    []int32
	depth  int
	leaves []*Leaf
	cells  [levels3 + 1][]*Cell
	rects  []Box
}
type Graph struct {
	net atomic.Pointer[Net]
}

const inf = math.MaxUint32

func (n *Net) leafOf(p Pt) int {
	i := 1
	for d := 0; d < n.depth; d++ {
		v := p.Lon
		if n.axis[i] {
			v = p.Lat
		}
		if v < n.cut[i] {
			i *= 2
		} else {
			i = 2*i + 1
		}
	}
	return i - 1<<n.depth
}
func (n *Net) vertex(id int64, p Pt) (uint32, bool) {
	if p.Lat == noCoord {
		return 0, false
	}
	k := n.leafOf(p)
	l := n.leaves[k]
	if i, ok := slices.BinarySearch(l.ids[:l.plain], id); ok {
		return uint32(k)<<localBits | uint32(i), true
	}
	return 0, false
}
func (n *Net) pt(v uint32) Pt { return n.leaves[v>>localBits].pts[v&(1<<localBits-1)] }
func (n *Net) out(v uint32) []Edge {
	l, i := n.leaves[v>>localBits], v&(1<<localBits-1)
	return l.edges[l.first[i]:l.first[i+1]]
}
func cost(e *Edge, p, dir int) uint32 {
	s := e.F[p]
	if dir == 1 {
		s = e.B[p]
	}
	if s == 0 {
		return inf
	}
	return e.Len * 360 / uint32(s)
}

func roadFilters() [][]*Filter {
	return [][]*Filter{{{K: "highway"}}, {{K: "route", Op: "=", V: "ferry"}}}
}
func roadsIn(s *Store, b *Box, fn func(*Obj, Speeds, Speeds)) {
	for _, f := range roadFilters() {
		s.Scan(&Scan{Types: 1 << WAY, Box: b, Filters: f}, func(h *Hit) bool {
			o := h.Obj()
			if a, r := waySpeeds(o); a != (Speeds{}) || r != (Speeds{}) {
				fn(o, a, r)
			}
			return true
		})
	}
}

// buildGraph rozřeže síť a sestaví všechny buňky.
func buildGraph(s *Store) *Graph {
	t0 := time.Now()
	n := &Net{}
	s.mu.RLock()
	// Hustota se odhaduje z koncových bodů cest
	var pts []Pt
	for _, f := range roadFilters() {
		s.Scan(&Scan{Types: 1 << WAY, Filters: f}, func(h *Hit) bool {
			b := h.Box
			pts = append(pts, Pt{b.S, b.W}, Pt{b.N, b.E})
			return true
		})
	}
	s.mu.RUnlock()
	for n.depth = levels3 * 2; len(pts)>>n.depth > 900 && n.depth < 19; n.depth++ {
	}
	n.axis, n.cut = make([]bool, 1<<n.depth), make([]int32, 1<<n.depth)
	n.rects = make([]Box, 1<<n.depth)
	var split func(i int, p []Pt, r Box)
	split = func(i int, p []Pt, r Box) {
		if i >= 1<<n.depth {
			n.rects[i-1<<n.depth] = r
			return
		}
		b := emptyBox()
		for _, q := range p {
			b.add(q)
		}
		if b.empty() {
			b = r
		}
		n.axis[i] = float64(b.N)-float64(b.S) > (float64(b.E)-float64(b.W))*cosLat(b.center().Lat)
		key := func(q Pt) int32 {
			if n.axis[i] {
				return q.Lat
			}
			return q.Lon
		}
		slices.SortFunc(p, func(a, b Pt) int { return int(key(a)) - int(key(b)) })
		c := b.center()
		n.cut[i] = key(c)
		if len(p) > 1 { // řez v nejširší mezeře poblízku středu protne méně silnic
			best, lo, hi := int32(-1), len(p)*9/20, len(p)*11/20
			for k := max(lo, 1); k <= min(hi, len(p)-1); k++ {
				if g := key(p[k]) - key(p[k-1]); g > best {
					best, n.cut[i] = g, key(p[k-1])+g/2+1
				}
			}
		}
		m := sort.Search(len(p), func(k int) bool { return key(p[k]) >= n.cut[i] })
		a, z := r, r
		if n.axis[i] {
			a.N, z.S = n.cut[i]-1, n.cut[i]
		} else {
			a.E, z.W = n.cut[i]-1, n.cut[i]
		}
		split(2*i, p[:m], a)
		split(2*i+1, p[m:], z)
	}
	split(1, pts, Box{-900000000, -1800000000, 900000000, 1800000000})
	pts = nil
	n.leaves = make([]*Leaf, 1<<n.depth)
	par(len(n.leaves), func(i int) { n.leaves[i] = n.buildLeaf(s, i) })
	par(len(n.leaves), func(i int) { n.link(i) })
	for l := 1; l <= levels3; l++ {
		n.cells[l] = make([]*Cell, 1<<(n.depth-int(shift[l])))
		par(len(n.cells[l]), func(i int) { n.cells[l][i] = n.customize(l, i) })
	}
	g := &Graph{}
	g.net.Store(n)
	nv, ne := 0, 0
	for _, l := range n.leaves {
		nv, ne = nv+len(l.pts), ne+len(l.edges)
	}
	for l := 1; l <= levels3; l++ {
		k, q := 0, 0
		for _, c := range n.cells[l] {
			k, q = k+len(c.v), q+3*4*len(c.v)*len(c.v)
		}
		log.Printf("graf úroveň %d: %d buněk, okraj průměrně %d, %d MB", l, len(n.cells[l]), k/len(n.cells[l]), q>>20)
	}
	log.Printf("graf: %d vrcholů, %d hran za %s", nv, ne, time.Since(t0).Round(time.Millisecond))
	return g
}
func par(n int, fn func(int)) {
	var wg sync.WaitGroup
	var next atomic.Int64
	for w := 0; w < runtime.GOMAXPROCS(0); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				fn(i)
			}
		}()
	}
	wg.Wait()
}

type turnRule struct {
	from, to int64
	only     bool
}

func (n *Net) buildLeaf(s *Store, k int) *Leaf {
	// Zámek jen na jednu buňku: dávky změn se mezi ně vejdou a graf je pak doplní.
	for s.waiting.Load() {
		time.Sleep(200 * time.Microsecond)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rect := n.rects[k]
	type road struct {
		o    *Obj
		f, b Speeds
	}
	var roads []road
	use := map[int64]uint8{}
	pt := map[int64]Pt{}
	inside := func(p Pt) bool { return p.Lat != noCoord && n.leafOf(p) == k }
	roadsIn(s, &rect, func(o *Obj, f, b Speeds) {
		if len(o.Refs) < 2 || len(o.Refs) > 65535 {
			return
		}
		roads = append(roads, road{o, f, b})
		for i, r := range o.Refs {
			if !inside(o.Pts[i]) {
				continue
			}
			pt[r] = o.Pts[i]
			if i == 0 || i == len(o.Refs)-1 || !inside(o.Pts[i-1]) || !inside(o.Pts[i+1]) {
				use[r] = 2
			} else if use[r] < 2 {
				use[r]++
			}
		}
	})
	slices.SortFunc(roads, func(a, b road) int { return int(a.o.ID - b.o.ID) })
	block := map[int64][3]bool{}
	s.Scan(&Scan{Types: 1 << NODE, Box: &rect, Filters: []*Filter{{K: "barrier"}}}, func(h *Hit) bool {
		if _, ok := pt[h.ID]; ok {
			if x := barrierBlocks(h.Obj()); x != [3]bool{} {
				block[h.ID], use[h.ID] = x, 2
			}
		}
		return true
	})
	rules := map[int64][]turnRule{}
	s.Scan(&Scan{Types: 1 << REL, Box: &rect, Filters: []*Filter{{K: "type", Op: "=", V: "restriction"}}}, func(h *Hit) bool {
		o := h.Obj()
		v := o.Get("restriction")
		if v == "" {
			v = o.Get("restriction:motorcar")
		}
		if len(v) < 4 || v[:3] != "no_" && v[:5] != "only_" {
			return true
		}
		var via int64
		var from, to []int64
		for _, m := range o.Mem {
			switch {
			case m.Role == "via" && m.T == NODE:
				via = m.ID
			case m.Role == "from" && m.T == WAY:
				from = append(from, m.ID)
			case m.Role == "to" && m.T == WAY:
				to = append(to, m.ID)
			}
		}
		if _, ok := pt[via]; ok {
			use[via] = 2
			for _, a := range from {
				for _, b := range to {
					rules[via] = append(rules[via], turnRule{a, b, v[:3] != "no_"})
				}
			}
		}
		return true
	})
	l := &Leaf{}
	for id, u := range use {
		if u > 1 {
			l.ids = append(l.ids, id)
		}
	}
	slices.Sort(l.ids)
	l.plain = len(l.ids)
	if l.plain > 1<<localBits-200 {
		log.Printf("buňka %d je přeplněná (%d vrcholů)", k, l.plain)
		l.ids = l.ids[:1<<localBits-200]
		l.plain = len(l.ids)
	}
	idx := make(map[int64]int, len(l.ids))
	for i, id := range l.ids {
		idx[id] = i
		l.pts = append(l.pts, pt[id])
	}
	adj := make([][]Edge, l.plain)
	type cr struct {
		v, e int
		node int64
		pt   Pt
	}
	var crs []cr
	for _, r := range roads {
		w := uint16(len(l.ways))
		l.ways, l.attr = append(l.ways, r.o.ID), append(l.attr, wayAttr(r.o))

		last, length := -1, 0.0
		for i := range r.o.Refs {
			if i > 0 && r.o.Pts[i].Lat != noCoord && r.o.Pts[i-1].Lat != noCoord {
				length += distM(r.o.Pts[i-1], r.o.Pts[i])
			}
			in := inside(r.o.Pts[i])
			v, ok := -1, false
			if in {
				v, ok = idx[r.o.Refs[i]]
				if !ok {
					v = -1
				}
			}
			if last >= 0 || ok {
				// hrana od posledního vrcholu, nebo přes hranici buňky (tam jsou vrcholy oba konce)
				cut := i > 0 && in != inside(r.o.Pts[i-1])
				if i > 0 && (ok || cut) {
					d := uint32(math.Round(length * 10))
					if last >= 0 {
						u := idx[r.o.Refs[last]]
						e := Edge{Len: d, F: r.f, B: r.b, Way: w, I: uint16(last), J: uint16(i)}
						if ok {
							e.To = uint32(v)
						} else if r.o.Pts[i].Lat != noCoord {
							crs = append(crs, cr{u, len(adj[u]), r.o.Refs[i], r.o.Pts[i]})
						}
						if ok || r.o.Pts[i].Lat != noCoord {
							adj[u] = append(adj[u], e)
						}
					}
					if ok {
						e := Edge{Len: d, F: r.b, B: r.f, Way: w, I: uint16(i)}
						if last >= 0 {
							e.To, e.J = uint32(idx[r.o.Refs[last]]), uint16(last)
							adj[v] = append(adj[v], e)
						} else if cut && r.o.Pts[i-1].Lat != noCoord {
							e.J = uint16(i - 1)
							crs = append(crs, cr{v, len(adj[v]), r.o.Refs[i-1], r.o.Pts[i-1]})
							adj[v] = append(adj[v], e)
						}
					}
				}
			}
			if ok {
				last, length = i, 0
			} else if !in {
				last, length = -1, 0
			}
		}
	}
	isCross := map[[2]int]bool{}
	for _, c := range crs {
		isCross[[2]int{c.v, c.e}] = true
	}
	// Závory: z uzlu se nedá pokračovat
	for id, x := range block {
		if v, ok := idx[id]; ok {
			for i := range adj[v] {
				for p := range x {
					if x[p] {
						adj[v][i].F[p] = 0
						if e := &adj[v][i]; !isCross[[2]int{v, i}] {
							for j := range adj[e.To] {
								if y := &adj[e.To][j]; int(y.To) == v && y.Way == e.Way && y.I == e.J {
									y.B[p] = 0
								}
							}
						}
					}
				}
			}
		}
	}
	// Zákazy odbočení: kdo přijede zakázaným směrem, dostane se do kopie křižovatky s menší nabídkou výjezdů.
	vias := make([]int64, 0, len(rules))
	for via := range rules {
		vias = append(vias, via)
	}
	slices.Sort(vias) // pevné pořadí: stejná data dají vždy stejnou buňku
	for _, via := range vias {
		rs, v := rules[via], idx[via]
		touch := false
		for i := range adj[v] {
			touch = touch || isCross[[2]int{v, i}]
		}
		if touch || block[via][CAR] {
			continue // křižovatka přímo na hranici buňky
		}
		base := slices.Clone(adj[v])
		for i, in := range base {
			var forbid func(int64) bool
			for _, r := range rs {
				if r.from == l.ways[in.Way] {
					f, r := forbid, r
					forbid = func(w int64) bool { return (w == r.to) != r.only || f != nil && f(w) }
				}
			}
			if forbid == nil || in.B[CAR] == 0 || int(in.To) == v {
				continue
			}
			c := len(l.ids)
			if c >= 1<<localBits-1 {
				break
			}
			l.ids, l.pts = append(l.ids, via), append(l.pts, pt[via])
			a := in.To
			// auto přijíždějící z a končí v kopii, ostatní profily v původním vrcholu
			for j := range adj[a] {
				if y := &adj[a][j]; int(y.To) == v && y.Way == in.Way && y.I == in.J {
					z := *y
					y.F[CAR] = 0
					z.To, z.F, z.B = uint32(c), Speeds{CAR: in.B[CAR]}, Speeds{}
					adj[a] = append(adj[a], z)
					break
				}
			}
			adj[v][i].B[CAR] = 0
			in.F, in.B = Speeds{}, Speeds{CAR: in.B[CAR]}
			nw := []Edge{in}
			for j, o := range base {
				if j == i || o.F[CAR] == 0 || forbid(l.ways[o.Way]) {
					continue
				}
				o.F, o.B = Speeds{CAR: o.F[CAR]}, Speeds{}
				nw = append(nw, o)
				adj[o.To] = append(adj[o.To], Edge{To: uint32(c), Len: o.Len, B: o.F, Way: o.Way, I: o.J, J: o.I})
			}
			adj = append(adj, nw)
		}
	}
	if s.dem != nil {
		hill := map[[3]uint16][2]uint8{}
		for v := range adj {
			for i := range adj[v] {
				e := &adj[v][i]
				k := [3]uint16{e.Way, e.I, e.J}
				h, ok := hill[k]
				if !ok {
					o := roads[e.Way].o
					p := slices.Clone(o.Pts[min(e.I, e.J) : max(e.I, e.J)+1])
					var hs []float64
					if o.Get("bridge") != "" || o.Get("tunnel") != "" { // model zná terén, ne vozovku
						hs = []float64{s.dem.at(p[0]), s.dem.at(p[len(p)-1])}
					} else {
						_, hs = s.dem.sample(p, 60)
					}
					up, down := climb(hs, 2)
					h = [2]uint8{uint8(min(255, math.Round(up))), uint8(min(255, math.Round(down)))}
					if e.I > e.J {
						h[0], h[1] = h[1], h[0]
					}
					hill[k], hill[[3]uint16{e.Way, e.J, e.I}] = h, [2]uint8{h[1], h[0]}
				}
				e.Up, e.Down = h[0], h[1]
			}
		}
	}
	for v := range adj {
		l.first = append(l.first, uint32(len(l.edges)))
		l.edges = append(l.edges, adj[v]...)
	}
	l.first = append(l.first, uint32(len(l.edges)))
	ext := map[uint32]bool{}
	for _, c := range crs {
		e := l.first[c.v] + uint32(c.e)
		ext[e] = true
		l.cross = append(l.cross, crossRef{e, c.node, c.pt})
	}
	for i := range l.edges {
		if !ext[uint32(i)] {
			l.edges[i].To |= uint32(k) << localBits
		}
	}
	return l
}

// link napojí hrany vedoucí do jiných buněk na aktuální čísla vrcholů.
func (n *Net) link(k int) {
	l := n.leaves[k]
	for _, c := range l.cross {
		e := &l.edges[c.edge]
		e.To = inf
		if v, ok := n.vertex(c.node, c.pt); ok {
			e.To = v
		}
	}
}

// customize spočítá nejkratší časy mezi okrajovými vrcholy buňky pro všechny profily.
func (n *Net) customize(l, i int) *Cell {
	c := &Cell{}
	for k := i << shift[l]; k < (i+1)<<shift[l]; k++ {
		lf := n.leaves[k]
		for _, x := range lf.cross {
			if to := lf.edges[x.edge].To; to != inf && int(to>>localBits)>>shift[l] != i {
				v := sort.Search(len(lf.first), func(j int) bool { return lf.first[j] > x.edge }) - 1
				c.v = append(c.v, uint32(k)<<localBits|uint32(v))
			}
		}
	}
	slices.Sort(c.v)
	c.v = slices.Compact(c.v)
	m := len(c.v)
	in := n.inner(l, i)
	src := make([]int, m)
	for j, v := range c.v {
		src[j] = in.index(v)
	}
	dist, h := make([]uint32, in.size), heap{}
	for p := range c.d {
		c.d[p] = make([]uint32, m*m)
		for j := range c.v {
			for x := range dist {
				dist[x] = inf
			}
			in.run(p, src[j], -1, dist, nil, &h)
			for x := range c.v {
				c.d[p][j*m+x] = dist[src[x]]
			}
		}
	}
	return c
}

// inner je malý graf uvnitř jedné buňky: na úrovni 1 skutečné silnice, výš průchody podřízených buněk.
type inner struct {
	n     *Net
	l, i  int
	size  int
	kids  []*Cell
	base  []int
	cross [][]Edge
}

func (n *Net) inner(l, i int) *inner {
	in := &inner{n: n, l: l, i: i}
	if l == 1 {
		in.size = len(n.leaves[i].pts)
		return in
	}
	w := 1 << (shift[l] - shift[l-1])
	for k := 0; k < w; k++ {
		c := n.cells[l-1][i*w+k]
		in.kids, in.base = append(in.kids, c), append(in.base, in.size)
		in.size += len(c.v)
	}
	in.cross = make([][]Edge, in.size)
	for k, c := range in.kids {
		for j, v := range c.v {
			for _, e := range n.out(v) {
				if e.To != inf && int(e.To>>localBits)>>shift[l] == i && int(e.To>>localBits)>>shift[l-1] != i*w+k {
					e.To = uint32(in.index(e.To))
					in.cross[in.base[k]+j] = append(in.cross[in.base[k]+j], e)
				}
			}
		}
	}
	return in
}
func (in *inner) index(v uint32) int {
	if in.l == 1 {
		return int(v & (1<<localBits - 1))
	}
	k := int(v>>localBits)>>shift[in.l-1] - in.i<<(shift[in.l]-shift[in.l-1])
	j, _ := slices.BinarySearch(in.kids[k].v, v)
	return in.base[k] + j
}
func (in *inner) vertex(x int) uint32 {
	if in.l == 1 {
		return uint32(in.i)<<localBits | uint32(x)
	}
	k := sort.SearchInts(in.base, x+1) - 1
	for x-in.base[k] >= len(in.kids[k].v) {
		k--
	}
	return in.kids[k].v[x-in.base[k]]
}

// run je Dijkstra uvnitř buňky. parent (když není nil) si pamatuje předchůdce pro rozbalení cesty.
func (in *inner) run(p, src, dst int, dist []uint32, parent []int32, h *heap) {
	*h = (*h)[:0]
	dist[src] = 0
	h.push(hitem{0, uint32(src)})
	for len(*h) > 0 {
		t := h.pop()
		u, d := int(t.v), uint32(t.k)
		if d > dist[u] {
			continue
		}
		if u == dst {
			return
		}
		relax := func(to int, w uint32) {
			if w != inf && d+w < dist[to] {
				dist[to] = d + w
				if parent != nil {
					parent[to] = int32(u)
				}
				h.push(hitem{uint64(d + w), uint32(to)})
			}
		}
		if in.l == 1 {
			lf := in.n.leaves[in.i]
			for k := lf.first[u]; k < lf.first[u+1]; k++ {
				if e := &lf.edges[k]; e.To != inf && int(e.To>>localBits) == in.i {
					relax(int(e.To&(1<<localBits-1)), cost(e, p, 0))
				}
			}
			continue
		}
		k := sort.SearchInts(in.base, u+1) - 1
		for u-in.base[k] >= len(in.kids[k].v) {
			k--
		}
		m := len(in.kids[k].v)
		row := in.kids[k].d[p][(u-in.base[k])*m:][:m]
		for j, w := range row {
			if w != inf {
				relax(in.base[k]+j, w)
			}
		}
		for j := range in.cross[u] {
			relax(int(in.cross[u][j].To), cost(&in.cross[u][j], p, 0))
		}
	}
}

// update přepočítá jen buňky, kterých se změna týká, a vymění je najednou.
func (g *Graph) update(s *Store, cs []Change) {
	old := g.net.Load()
	hit := map[int]bool{}
	for _, c := range cs {
		for _, o := range []*Obj{c.Old, c.New} {
			if o == nil {
				continue
			}
			switch o.T {
			case NODE:
				if o.Get("barrier") != "" {
					hit[old.leafOf(o.Pt)] = true
				}
			case WAY:
				if f, b := waySpeeds(o); f != (Speeds{}) || b != (Speeds{}) {
					for _, p := range o.Pts {
						if p.Lat != noCoord {
							hit[old.leafOf(p)] = true
						}
					}
				}
			case REL:
				if o.Get("type") == "restriction" {
					for _, m := range o.Mem {
						if m.T == NODE && m.Role == "via" {
							s.mu.RLock()
							p := s.loc(m.ID, s.seg.nodes.cursor())
							s.mu.RUnlock()
							if p.Lat != noCoord {
								hit[old.leafOf(p)] = true
							}
						}
					}
				}
			}
		}
	}
	if len(hit) == 0 {
		return
	}
	n := &Net{axis: old.axis, cut: old.cut, depth: old.depth, rects: old.rects, leaves: slices.Clone(old.leaves)}
	for l := 1; l <= levels3; l++ {
		n.cells[l] = slices.Clone(old.cells[l])
	}
	near := map[int]bool{}
	note := func(k int) {
		for _, x := range n.leaves[k].cross {
			if to := n.leaves[k].edges[x.edge].To; to != inf {
				near[int(to>>localBits)] = true
			}
		}
	}
	for k := range hit {
		note(k)
		n.leaves[k] = n.buildLeaf(s, k)
	}
	for k := range hit {
		n.link(k)
		note(k)
	}
	for k := range near {
		if !hit[k] {
			c := *n.leaves[k]
			c.edges = slices.Clone(c.edges)
			n.leaves[k] = &c
			n.link(k)
		}
	}
	for l := 1; l <= levels3; l++ {
		var todo []int
		for k := range hit {
			if i := k >> shift[l]; !slices.Contains(todo, i) {
				todo = append(todo, i)
			}
		}
		par(len(todo), func(i int) { n.cells[l][todo[i]] = n.customize(l, todo[i]) })
	}
	g.net.Store(n)
}
