package main

import (
	"errors"
	"math"
	"slices"
	"sort"
	"sync"
	"time"
)

// ---- Přichycení bodu k nejbližší sjízdné cestě
type Snap struct {
	At   Pt
	Dist float64
	ways []snapWay
}
type snapWay struct {
	o    *Obj
	f, b Speeds
	i    int // úsek Pts[i]..Pts[i+1]
	t    float64
	at   Pt
	d    float64
}
type seed struct {
	v    uint32
	cost uint32
	via  int // index do Snap.ways
	ref  int // pořadí uzlu na cestě
}

func (s *Store) snap(p Pt, prof int, maxM float64) *Snap {
	for r := 60.0; ; r *= 4 {
		r = min(r, maxM)
		b := boxAround(Box{p.Lat, p.Lon, p.Lat, p.Lon}, r)
		var c []snapWay
		roadsIn(s, &b, func(o *Obj, f, k Speeds) {
			if f[prof] == 0 && k[prof] == 0 {
				return
			}
			best := snapWay{o: o, f: f, b: k, d: math.Inf(1)}
			for i := 1; i < len(o.Pts); i++ {
				if o.Pts[i].Lat == noCoord || o.Pts[i-1].Lat == noCoord {
					continue
				}
				if d, t := segDist(p, o.Pts[i-1], o.Pts[i]); d < best.d {
					best.d, best.i, best.t, best.at = d, i-1, t, lerp(o.Pts[i-1], o.Pts[i], t)
				}
			}
			if best.d <= r {
				c = append(c, best)
			}
		})
		if len(c) > 0 {
			sort.Slice(c, func(i, j int) bool { return c[i].d < c[j].d })
			lim := c[0].d*1.5 + 15 // blízké alternativy, kdyby nejbližší cesta nikam nevedla
			k := 1
			for k < len(c) && k < 6 && c[k].d <= lim {
				k++
			}
			return &Snap{c[0].at, c[0].d, c[:k]}
		}
		if r >= maxM {
			return nil
		}
	}
}

// seeds najde nejbližší vrcholy grafu na obě strany od přichyceného bodu.
func (n *Net) seeds(sn *Snap, prof, dir int) []seed { return n.seedsFor(sn, prof, dir, nil) }
func (n *Net) seedsFor(sn *Snap, prof, dir int, o *RouteOpt) (out []seed) {
	for wi, w := range sn.ways {
		add := func(i, step int, sp uint8, first float64) {
			if sp == 0 {
				return
			}
			d := first
			for j := i; j >= 0 && j < len(w.o.Refs); j += step {
				if j != i {
					d += distM(w.o.Pts[j], w.o.Pts[j-step])
				}
				if v, ok := n.vertex(w.o.Refs[j], w.o.Pts[j]); ok {
					c := d * 3600 / float64(sp)
					if o != nil {
						a := wayAttr(w.o)
						if c, _ = o.price(sp, uint32(d*10), &a, w.o.ID, 0, 0); c >= inf {
							return
						}
						c = math.Ceil(c)
					}
					out = append(out, seed{v, uint32(c) + uint32(w.d*720), wi, j})
					return
				}
			}
		}
		f, b := w.f[prof], w.b[prof]
		if dir == 1 {
			f, b = b, f
		}
		add(w.i+1, 1, f, distM(w.at, w.o.Pts[w.i+1]))
		add(w.i, -1, b, distM(w.at, w.o.Pts[w.i]))
	}
	return
}

// ---- Hledání
type label struct {
	key, d, par, ep uint32
	kind            uint8 // 0 silnice, jinak úroveň použitého průchodu buňkou
}
type labels struct {
	a  []label
	n  int
	ep uint32 // číslo hledání: místo mazání tabulky se jen zvýší
}

func (t *labels) reset() {
	if t.ep++; len(t.a) == 0 || len(t.a) > 1<<18 || t.ep == 0 {
		t.a, t.ep = make([]label, 1<<13), 1
	}
	t.n = 0
}
func (t *labels) get(k uint32) *label { // klíče jsou posunuté o 1, 0 = volno
	for i := (k * 2654435761) & uint32(len(t.a)-1); ; i = (i + 1) & uint32(len(t.a)-1) {
		if t.a[i].key == k+1 && t.a[i].ep == t.ep {
			return &t.a[i]
		}
		if t.a[i].ep != t.ep {
			if t.n*2 > len(t.a) {
				old := t.a
				t.a, t.n = make([]label, 2*len(old)), 0
				for _, l := range old {
					if l.ep == t.ep {
						*t.get(l.key - 1) = l
					}
				}
				return t.get(k)
			}
			t.n++
			t.a[i] = label{key: k + 1, d: inf, ep: t.ep}
			return &t.a[i]
		}
	}
}

type search struct {
	n    *Net
	prof int
	mark [levels3 + 1][]bool
	lab  [2]labels
	h    [2]heap
	cust *RouteOpt
	best uint32 // dosud nejlepší celá trasa, delší větve se nerozvíjejí
	Work int
}

var pool = sync.Pool{New: func() any { return &search{} }}

func newSearch(n *Net, prof int) *search {
	q := pool.Get().(*search)
	q.n, q.prof, q.Work, q.best, q.cust = n, prof, 0, inf, nil
	for l := 1; l <= levels3; l++ {
		if len(q.mark[l]) != len(n.cells[l]) {
			q.mark[l] = make([]bool, len(n.cells[l]))
		} else {
			clear(q.mark[l])
		}
	}
	for d := range q.lab {
		q.lab[d].reset()
		q.h[d] = q.h[d][:0]
	}
	return q
}
func (q *search) touch(v uint32) {
	for l := 1; l <= levels3; l++ {
		q.mark[l][v>>localBits>>shift[l]] = true
	}
}
func (q *search) level(v uint32) int {
	for l := levels3; l > 0; l-- {
		if !q.mark[l][v>>localBits>>shift[l]] {
			return l
		}
	}
	return 0
}
func (q *search) start(dir int, ss []seed) {
	for _, s := range ss {
		if l := q.lab[dir].get(s.v); s.cost < l.d {
			l.d, l.par, l.kind = s.cost, inf, 0
			q.h[dir].push(hitem{uint64(s.cost), s.v})
		}
	}
}

// step uzavře jeden vrchol a rozvine jeho hrany na nejvyšší použitelné úrovni.
func (q *search) step(dir int, flat bool) (v, d uint32, ok bool) {
	for len(q.h[dir]) > 0 {
		t := q.h[dir].pop()
		v, d = t.v, uint32(t.k)
		lb := *q.lab[dir].get(v)
		if d > lb.d {
			continue
		}
		q.Work++
		lvl := 0
		if !flat {
			lvl = q.level(v)
		}
		cell := v >> localBits >> shift[lvl]
		for _, e := range q.n.out(v) {
			if e.To == inf || lvl > 0 && e.To>>localBits>>shift[lvl] == cell {
				continue
			}
			if w := q.weigh(v, &e, dir); w != inf {
				q.relax(dir, v, e.To, d+w, 0)
			}
		}
		if lvl > 0 && lb.kind == 0 { // dva průchody stejnou buňkou za sebou nemají smysl
			c := q.n.cells[lvl][cell]
			if i, found := slices.BinarySearch(c.v, v); found {
				m := len(c.v)
				for j, to := range c.v {
					w := c.d[q.prof][i*m+j]
					if dir == 1 {
						w = c.d[q.prof][j*m+i]
					}
					if w != inf && j != i {
						q.relax(dir, v, to, d+w, uint8(lvl))
					}
				}
			}
		}
		return v, d, true
	}
	return 0, 0, false
}
func (q *search) weigh(v uint32, e *Edge, dir int) uint32 {
	if q.cust != nil {
		return q.cust.edgeCost(q.n, v, e, dir)
	}
	return cost(e, q.prof, dir)
}
func (q *search) relax(dir int, from, to, d uint32, kind uint8) {
	if d >= q.best {
		return
	}
	if l := q.lab[dir].get(to); d < l.d {
		l.d, l.par, l.kind = d, from, kind
		q.h[dir].push(hitem{uint64(d), to})
	}
}

type hop struct {
	from, to uint32
	e        Edge
}

// route vrátí nejkratší čas a posloupnost skutečných hran.
func (q *search) route(a, b []seed) (uint32, []hop, uint32, uint32) {
	for _, s := range slices.Concat(a, b) {
		q.touch(s.v)
	}
	q.start(0, a)
	q.start(1, b)
	best, meet := uint32(inf), uint32(inf)
	for len(q.h[0]) > 0 && len(q.h[1]) > 0 {
		if q.h[0][0].k+q.h[1][0].k >= uint64(best) {
			break
		}
		dir := 0
		if q.h[1][0].k < q.h[0][0].k {
			dir = 1
		}
		v, d, ok := q.step(dir, false)
		if !ok {
			break
		}
		if o := q.lab[1-dir].get(v).d; o != inf && d+o < best {
			best, meet = d+o, v
			q.best = best
		}
	}
	if best == inf {
		return inf, nil, 0, 0
	}
	var seq []hop
	var back []label
	for v := meet; ; {
		l := *q.lab[0].get(v)
		if l.par == inf {
			break
		}
		back = append(back, l)
		v = l.par
	}
	for i := len(back) - 1; i >= 0; i-- {
		seq = q.n.unpack(seq, back[i].par, back[i].key-1, int(back[i].kind), q.prof)
	}
	end := meet
	for v := meet; ; {
		l := *q.lab[1].get(v)
		if l.par == inf {
			end = v
			break
		}
		seq = q.n.unpack(seq, v, l.par, int(l.kind), q.prof)
		v = l.par
	}
	first := meet
	if len(back) > 0 {
		first = back[len(back)-1].par
	}
	return best, seq, first, end
}

// unpack rozbalí průchod buňkou na skutečné silnice, úroveň po úrovni.
func (n *Net) unpack(out []hop, u, v uint32, l, prof int) []hop {
	if l == 0 {
		var b *Edge
		es := n.out(u)
		for i := range es {
			if e := &es[i]; e.To == v && cost(e, prof, 0) != inf && (b == nil || cost(e, prof, 0) < cost(b, prof, 0)) {
				b = e
			}
		}
		if b != nil {
			out = append(out, hop{u, v, *b})
		}
		return out
	}
	in := n.inner(l, int(u>>localBits>>shift[l]))
	dist, par := make([]uint32, in.size), make([]int32, in.size)
	for i := range dist {
		dist[i] = inf
	}
	a, b := in.index(u), in.index(v)
	var h heap
	in.run(prof, a, b, dist, par, &h)
	var seq []int
	for x := b; x != a; x = int(par[x]) {
		seq = append(seq, x)
	}
	prev := u
	for i := len(seq) - 1; i >= 0; i-- {
		w := in.vertex(seq[i])
		kl := 0
		if l > 1 && prev>>localBits>>shift[l-1] == w>>localBits>>shift[l-1] {
			kl = l - 1
		}
		out = n.unpack(out, prev, w, kl, prof)
		prev = w
	}
	return out
}

// many spočítá časy z jednoho místa do mnoha cílů (dir 1 = z cílů do místa).
func (n *Net) many(prof, dir int, from []seed, to [][]seed) []uint32 {
	q := newSearch(n, prof)
	defer pool.Put(q)
	want := map[uint32][]int{}
	open := 0
	for _, s := range from {
		q.touch(s.v)
	}
	res := make([]uint32, len(to))
	for i, t := range to {
		res[i] = inf
		for _, s := range t {
			q.touch(s.v)
			if want[s.v] == nil {
				open++
			}
			want[s.v] = append(want[s.v], i)
		}
	}
	q.start(dir, from)
	for open > 0 {
		v, d, ok := q.step(dir, false)
		if !ok {
			break
		}
		if w, hit := want[v]; hit {
			open--
			for _, i := range w {
				for _, s := range to[i] {
					if s.v == v {
						res[i] = min(res[i], d+s.cost)
					}
				}
			}
			delete(want, v)
		}
	}
	return res
}

var errNoRoute = errors.New("mezi body nevede žádná cesta pro zvolený způsob dopravy")
var errNoSnap = errors.New("v okolí bodu není žádná vhodná cesta")

type Leg struct {
	Sec, M float64
	Geom   []Pt
	Steps  []Step
	Work   int
	Cost   uint32
	Ways   map[int64]float64             // délka po jednotlivých cestách
	Seq    []wayPass                     // projeté cesty po sobě, s časem vjezdu od začátku úseku
	Mix    map[string]map[string]float64 // složení trasy: povrch, druh cesty, osvětlení
}
type wayPass struct {
	Way int64
	Sec float64
	Fwd bool // po směru cesty
}
type Step struct {
	Name, Turn string
	M, Sec     float64
	At         Pt
}

func (s *Store) leg(a, b *Snap, prof int) (*Leg, error) { return s.legFor(a, b, prof, nil) }

// legFor najde trasu mezi dvěma body, s opt podle vlastních přání.
func (s *Store) legFor(a, b *Snap, prof int, opt *RouteOpt) (*Leg, error) {
	n := s.graph.net.Load()
	out := &Leg{Ways: map[int64]float64{}, Mix: map[string]map[string]float64{"surface": {}, "highway": {}, "lit": {}, "smoothness": {}}}
	count := func(o *Obj, m float64) {
		out.Ways[o.ID] += m
		for k, v := range out.Mix {
			x := o.Get(k)
			if x == "" {
				x = "?"
				if k == "highway" {
					x = "ferry"
				}
			}
			v[x] += m
		}
	}
	secs := func(o *Obj, m float64, sp uint8, up, down uint8) float64 {
		if opt == nil { // stoupání jako ve vlastním nastavení: pěšky hodina na 600 m, na kole podle výkonu
			t := m * 3.6 / float64(max(sp, 1))
			switch prof {
			case FOOT:
				t += float64(up) * 6
			case BIKE:
				t += float64(up) * 8
			}
			return t
		}
		at := wayAttr(o)
		_, ms := opt.price(max(sp, 1), uint32(m*10), &at, 0, up, down)
		if c := opt.speedCap[o.ID]; c > 0 { // časově snížená rychlost
			ms = max(ms, m*3600/c)
		}
		return ms / 1000
	}
	pass := func(o *Obj, fwd bool) {
		if k := len(out.Seq); k == 0 || out.Seq[k-1].Way != o.ID {
			out.Seq = append(out.Seq, wayPass{o.ID, out.Sec, fwd})
		}
	}
	// Oba body na stejném úseku téže cesty
	for _, x := range a.ways {
		for _, y := range b.ways {
			if x.o.ID != y.o.ID || x.o.Ver != y.o.Ver {
				continue
			}
			fw := x.i < y.i || x.i == y.i && x.t <= y.t
			sp := x.f[prof]
			if !fw {
				sp = x.b[prof]
			}
			lo, hi := min(x.i, y.i)+1, max(x.i, y.i)
			direct := sp > 0
			if direct && opt != nil {
				at := wayAttr(x.o)
				c, _ := opt.price(sp, 10, &at, x.o.ID, 0, 0)
				direct = c < inf && len(opt.areas) == 0
			}
			for k := lo; k <= hi && direct; k++ {
				if _, v := n.vertex(x.o.Refs[k], x.o.Pts[k]); v {
					direct = false
				}
			}
			if !direct {
				continue
			}
			out.Geom = []Pt{x.at}
			if fw {
				out.Geom = append(out.Geom, x.o.Pts[lo:hi+1]...)
			} else {
				for k := hi; k >= lo; k-- {
					out.Geom = append(out.Geom, x.o.Pts[k])
				}
			}
			out.Geom = append(out.Geom, y.at)
			out.M = lineLen(out.Geom)
			out.Sec = secs(x.o, out.M, sp, 0, 0)
			out.Seq = []wayPass{{x.o.ID, 0, fw}}
			count(x.o, out.M)
			out.Steps = []Step{{Name: wayName(x.o), Turn: "start", M: out.M, Sec: out.Sec, At: x.at}}
			return out, nil
		}
	}
	sa, sb := n.seedsFor(a, prof, 0, opt), n.seedsFor(b, prof, 1, opt)
	if len(sa) == 0 || len(sb) == 0 {
		return nil, errNoRoute
	}
	var hops []hop
	var first, last uint32
	if opt == nil {
		q := newSearch(n, prof)
		defer pool.Put(q)
		out.Cost, hops, first, last = q.route(sa, sb)
		out.Work = q.Work
	} else {
		var err error
		if out.Cost, hops, first, last, out.Work, err = n.custom(opt, sa, sb, time.Now().Add(12*time.Second)); err != nil {
			return nil, err
		}
		if out.Cost == inf {
			return nil, errNoRoute
		}
	}
	if hops == nil && first == last && first == 0 {
		return nil, errNoRoute
	}
	best := func(ss []seed, v uint32) (r seed) {
		r.cost = inf
		for _, s := range ss {
			if s.v == v && s.cost < r.cost {
				r = s
			}
		}
		return
	}
	add := func(o *Obj, pts []Pt, sp uint8, up, down uint8, fwd bool) {
		pass(o, fwd)
		m := lineLen(pts)
		sec := secs(o, m, sp, up, down)
		count(o, m)
		name := wayName(o)
		k := len(out.Steps)
		turn := "start"
		if k > 0 {
			turn = turnOf(out.Geom, pts)
		}
		if k > 0 && out.Steps[k-1].Name == name && (turn == "rovně" || name != "") {
			out.Steps[k-1].M += m
			out.Steps[k-1].Sec += sec
		} else if m > 0 || k == 0 {
			out.Steps = append(out.Steps, Step{name, turn, m, sec, pts[0]})
		}
		out.M, out.Sec = out.M+m, out.Sec+sec
		if len(out.Geom) > 0 {
			pts = pts[1:]
		}
		out.Geom = append(out.Geom, pts...)
	}
	x := best(sa, first)
	w := a.ways[x.via]
	pts := []Pt{w.at}
	if x.ref > w.i {
		pts = append(pts, w.o.Pts[w.i+1:x.ref+1]...)
		add(w.o, pts, w.f[prof], 0, 0, true)
	} else {
		for k := w.i; k >= x.ref; k-- {
			pts = append(pts, w.o.Pts[k])
		}
		add(w.o, pts, w.b[prof], 0, 0, false)
	}
	for _, h := range hops {
		id := n.leaves[h.from>>localBits].ways[h.e.Way]
		o := s.Get(WAY, id)
		if o == nil || int(max(h.e.I, h.e.J)) >= len(o.Pts) {
			continue // cesta se právě změnila, geometrii úseku vynecháme
		}
		i, j := int(h.e.I), int(h.e.J)
		p := slices.Clone(o.Pts[min(i, j) : max(i, j)+1])
		if i > j {
			slices.Reverse(p)
		}
		add(o, p, h.e.F[prof], h.e.Up, h.e.Down, i < j)
	}
	y := best(sb, last)
	w = b.ways[y.via]
	pts = nil
	if y.ref > w.i { // cíl leží před vrcholem, jede se proti směru cesty
		for k := y.ref; k > w.i; k-- {
			pts = append(pts, w.o.Pts[k])
		}
		add(w.o, append(pts, w.at), w.b[prof], 0, 0, false)
	} else {
		add(w.o, append(slices.Clone(w.o.Pts[y.ref:w.i+1]), w.at), w.f[prof], 0, 0, true)
	}
	return out, nil
}
func wayName(o *Obj) string {
	n, r := o.Get("name"), o.Get("ref")
	if n == "" {
		return r
	}
	if r != "" {
		return n + " (" + r + ")"
	}
	return n
}
func bearing(a, b Pt) float64 {
	return math.Atan2(float64(int64(b.Lon)-int64(a.Lon))*cosLat(a.Lat), float64(int64(b.Lat)-int64(a.Lat))) * 180 / math.Pi
}
func turnOf(done, next []Pt) string {
	at := done[len(done)-1]
	from, to := at, at
	for i := len(done) - 2; i >= 0 && distM(from, at) < 12; i-- {
		from = done[i]
	}
	for i := 1; i < len(next) && distM(to, at) < 12; i++ {
		to = next[i]
	}
	if from == at || to == at {
		return "rovně"
	}
	d := math.Mod(bearing(at, to)-bearing(from, at)+540, 360) - 180
	switch a := math.Abs(d); {
	case a < 30:
		return "rovně"
	case a > 160:
		return "otočit"
	case d > 0 && a < 60:
		return "mírně vpravo"
	case d > 0:
		return "vpravo"
	case a < 60:
		return "mírně vlevo"
	}
	return "vlevo"
}

// ---- Dosažitelnost jako rastr: slouží polygonu i filtru (reach:...)
type Raster struct {
	o       Pt
	dy, dx  float64
	w, h    int
	c       []uint32 // nejkratší čas do buňky v ms
	Box     Box
	Reached int
}

func (r *Raster) at(p Pt) uint32 {
	x, y := int(math.Floor(float64(int64(p.Lon)-int64(r.o.Lon))/r.dx)), int(math.Floor(float64(int64(p.Lat)-int64(r.o.Lat))/r.dy))
	if x < 0 || y < 0 || x >= r.w || y >= r.h {
		return inf
	}
	return r.c[y*r.w+x]
}
func (s *Store) reachable(p Pt, prof int, sec float64, back bool) (*Raster, error) {
	return s.reachableFor(p, prof, sec, back, nil)
}
func (s *Store) reachableFor(p Pt, prof int, sec float64, back bool, opt *RouteOpt) (*Raster, error) {
	sn := s.snap(p, prof, 2000)
	if sn == nil {
		return nil, errNoSnap
	}
	n := s.graph.net.Load()
	dir := 0
	if back {
		dir = 1
	}
	q := newSearch(n, prof)
	defer pool.Put(q)
	q.cust = opt
	q.start(dir, n.seedsFor(sn, prof, dir, opt))
	lim := uint32(sec * 1000)
	type run struct {
		a, b   Pt
		ta, tb uint32
	}
	runs := []run{{p, sn.At, 0, uint32(sn.Dist * 720)}}
	box := emptyBox()
	box.add(p)
	for {
		v, d, ok := q.step(dir, true)
		if !ok || d > lim {
			break
		}
		a := n.pt(v)
		box.add(a)
		for _, e := range n.out(v) {
			if e.To == inf {
				continue
			}
			w := q.weigh(v, &e, dir)
			if w == inf {
				continue
			}
			b, t := n.pt(e.To), d+w
			if t > lim {
				b = lerp(a, b, float64(lim-d)/float64(w))
				t = lim
			}
			box.add(b)
			runs = append(runs, run{a, b, d, t})
		}
	}
	cell := max(40, boxSpan(box)/500)
	box = boxAround(box, 3*cell)
	r := &Raster{o: Pt{box.S, box.W}, Box: box, Reached: q.Work, dy: cell / mPerUnit, dx: cell / mPerUnit / cosLat(box.center().Lat)}
	r.w, r.h = int((float64(box.E)-float64(box.W))/r.dx)+1, int((float64(box.N)-float64(box.S))/r.dy)+1
	r.c = make([]uint32, r.w*r.h)
	for i := range r.c {
		r.c[i] = inf
	}
	for _, x := range runs {
		k := int(distM(x.a, x.b)/cell*1.5) + 1
		for i := 0; i <= k; i++ {
			f := float64(i) / float64(k)
			c := lerp(x.a, x.b, f)
			t := x.ta + uint32(f*float64(x.tb-x.ta))
			cx, cy := int((float64(c.Lon)-float64(box.W))/r.dx), int((float64(c.Lat)-float64(box.S))/r.dy)
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					if X, Y := cx+dx, cy+dy; X >= 0 && Y >= 0 && X < r.w && Y < r.h && t < r.c[Y*r.w+X] {
						r.c[Y*r.w+X] = t
					}
				}
			}
		}
	}
	return r, nil
}

// outline obkreslí oblast dostupnou do daného času.
func (r *Raster) outline(lim uint32) [][]Pt {
	in := func(x, y int) bool { return x >= 0 && y >= 0 && x < r.w && y < r.h && r.c[y*r.w+x] <= lim }
	type c2 [2]int
	next := map[c2][]c2{}
	for y := 0; y < r.h; y++ {
		for x := 0; x < r.w; x++ {
			if !in(x, y) {
				continue
			}
			add := func(a, b c2) { next[a] = append(next[a], b) }
			if !in(x, y-1) {
				add(c2{x, y}, c2{x + 1, y})
			}
			if !in(x+1, y) {
				add(c2{x + 1, y}, c2{x + 1, y + 1})
			}
			if !in(x, y+1) {
				add(c2{x + 1, y + 1}, c2{x, y + 1})
			}
			if !in(x-1, y) {
				add(c2{x, y + 1}, c2{x, y})
			}
		}
	}
	var keys []c2
	for k := range next {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b c2) int { return (a[1]-b[1])*(r.w+2) + a[0] - b[0] })
	var out [][]Pt
	for _, s := range keys {
		for len(next[s]) > 0 {
			var g []c2
			for c := s; ; {
				l := next[c]
				if len(l) == 0 {
					break
				}
				n := l[len(l)-1]
				next[c] = l[:len(l)-1]
				if k := len(g); k > 1 && (g[k-1][0]-g[k-2][0])*(c[1]-g[k-1][1]) == (g[k-1][1]-g[k-2][1])*(c[0]-g[k-1][0]) {
					g[k-1] = c
				} else {
					g = append(g, c)
				}
				if c = n; c == s {
					break
				}
			}
			if len(g) < 4 {
				continue
			}
			var ring []Pt
			for i, a := range g { // zkosené rohy místo schodů
				b := g[(i+1)%len(g)]
				ring = append(ring, Pt{r.o.Lat + int32(float64(a[1]+b[1])/2*r.dy), r.o.Lon + int32(float64(a[0]+b[0])/2*r.dx)})
			}
			out = append(out, append(ring, ring[0]))
		}
	}
	return out
}
func (q *Query) reach() []region {
	q.need(":")
	prof := slices.Index(profName, q.str())
	if prof < 0 {
		q.fail("reach čeká car, bike nebo foot, například (reach:foot,600,49.74,13.37)")
	}
	q.need(",")
	sec := q.num()
	var pts []Pt
	if q.try(",") {
		la := q.num()
		q.need(",")
		pts = append(pts, mkPt(la, q.num()))
	} else {
		for _, o := range q.sets["_"] {
			pts = append(pts, o.Box.center())
		}
	}
	if sec <= 0 || sec > 7200 || len(pts) > 50 {
		q.fail("reach umí 1 až 7200 sekund a nejvýš 50 výchozích bodů")
	}
	if q.s.graph == nil {
		q.fail("silniční síť se ještě připravuje")
	}
	out := []region{}
	for _, p := range pts {
		r, err := q.s.reachable(p, prof, sec, false)
		if err != nil {
			continue
		}
		out = append(out, region{r.Box, func(o *Obj) bool {
			if o.T == NODE {
				return r.at(o.Pt) != inf
			}
			return r.at(o.Box.center()) != inf || slices.ContainsFunc(q.geom(o), func(l []Pt) bool {
				return slices.ContainsFunc(l, func(p Pt) bool { return p.Lat != noCoord && r.at(p) != inf })
			})
		}})
	}
	return out
}
