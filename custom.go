package main

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ---- Trasy podle vlastních přání. Předpočítané časy platí jen pro výchozí nastavení, ale jsou to přesné
// dolní odhady: žádné přání cestu nezrychlí víc, než připouští známý poměr. Hledání A* s tímto odhadem
// proto najde skutečně nejlepší trasu a přitom projde jen úzký pruh kolem ní.
const (
	fToll uint32 = 1 << iota
	fMotorway
	fTrunk
	fFerry
	fUnpaved
	fCobble
	fSteps
	fTunnel
	fBridge
	fTrack
	fMain
	fLiving
	fService
	fCycle
	fPath
	fLit
	fUnlit
	fPaved
	fQuiet
	fNoWheel
	fWheel
	fNoHGV
	fSidewalk
	fFerrata
)

var avoidFlags = map[string]uint32{"via_ferrata": fFerrata, "motorway": fMotorway, "trunk": fTrunk, "toll": fToll, "ferry": fFerry, "unpaved": fUnpaved, "cobblestone": fCobble, "steps": fSteps, "tunnel": fTunnel, "bridge": fBridge, "track": fTrack, "main": fMain | fTrunk, "living_street": fLiving, "service": fService, "unlit": fUnlit, "path": fPath}
var preferFlags = map[string]uint32{"cycleway": fCycle, "paved": fPaved, "lit": fLit, "quiet": fQuiet, "path": fPath | fTrack, "unpaved": fUnpaved, "sidewalk": fSidewalk | fPath}
var unpavedVals = map[string]bool{"unpaved": true, "gravel": true, "fine_gravel": true, "compacted": true, "ground": true, "dirt": true, "earth": true, "grass": true, "sand": true, "mud": true, "pebblestone": true, "woodchips": true, "rock": true, "grass_paver": true}
var smoothRank = map[string]uint8{"excellent": 1, "good": 2, "intermediate": 3, "bad": 4, "very_bad": 5, "horrible": 6, "very_horrible": 7, "impassable": 8}

func dims(v string, unit float64) uint8 { // „3.8“, „3.8 m“, „3,8“; neznámý zápis se neomezuje
	v = strings.TrimSpace(strings.TrimRight(strings.ReplaceAll(v, ",", "."), " tm"))
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return 0
	}
	return uint8(min(255, math.Floor(f*unit+1e-6)))
}
func wayAttr(o *Obj) (a WayAttr) {
	h, sf := o.Get("highway"), o.Get("surface")
	on := func(c bool, f uint32) {
		if c {
			a.Flags |= f
		}
	}
	yes := func(k string) bool { v := o.Get(k); return v != "" && v != "no" }
	on(o.Get("toll") == "yes" || o.Get("toll:motorcar") == "yes" || strings.HasPrefix(h, "motorway") && o.Get("toll") == "", fToll)
	on(strings.HasPrefix(h, "motorway") || o.Get("motorroad") == "yes", fMotorway)
	on(strings.HasPrefix(h, "trunk"), fTrunk)
	on(strings.HasPrefix(h, "primary") || strings.HasPrefix(h, "secondary"), fMain)
	on(h == "", fFerry)
	tt := o.Get("tracktype")
	unp := unpavedVals[sf] || sf == "" && (h == "track" && tt != "grade1" || h == "bridleway" || h == "path" && o.Get("bicycle") != "designated")
	on(unp, fUnpaved)
	on(!unp && h != "", fPaved)
	on(sf == "sett" || sf == "cobblestone" || sf == "unhewn_cobblestone", fCobble)
	on(h == "steps", fSteps)
	on(yes("tunnel"), fTunnel)
	on(yes("bridge"), fBridge)
	on(h == "track", fTrack)
	on(h == "living_street", fLiving)
	on(h == "service", fService)
	on(h == "cycleway" || o.Get("bicycle") == "designated" || first(o, "cycleway", "cycleway:both", "cycleway:right") == "track" || first(o, "cycleway", "cycleway:both", "cycleway:right") == "lane", fCycle)
	on(h == "path" || h == "footway" || h == "pedestrian" || h == "cycleway" || h == "bridleway", fPath)
	on(o.Get("lit") == "yes", fLit)
	on(o.Get("lit") == "no", fUnlit)
	on(h == "residential" || h == "living_street" || h == "track" || h == "cycleway" || h == "path" || h == "footway" || h == "pedestrian" || h == "unclassified" || h == "service", fQuiet)
	on(o.Get("wheelchair") == "no", fNoWheel)
	on(o.Get("wheelchair") == "yes" || o.Get("wheelchair") == "designated", fWheel)
	on(o.Get("hgv") == "no" || o.Get("goods") == "no", fNoHGV)
	sw := first(o, "sidewalk", "sidewalk:both", "sidewalk:right", "sidewalk:left")
	on(sw != "" && sw != "no" && sw != "none", fSidewalk)
	a.Height, a.Width, a.Length = dims(o.Get("maxheight"), 10), dims(first(o, "maxwidth", "maxwidth:physical"), 10), dims(o.Get("maxlength"), 2)
	a.Weight, a.Axle = dims(o.Get("maxweight"), 2), dims(o.Get("maxaxleload"), 2)
	a.Smooth = smoothRank[o.Get("smoothness")]
	a.SAC, a.Vis, a.MTB = sacRank[o.Get("sac_scale")], visRank[o.Get("trail_visibility")], mtbScale(o)
	if inc := strings.TrimSuffix(o.Get("incline"), "%"); inc != "" {
		if f, err := strconv.ParseFloat(strings.TrimPrefix(inc, "-"), 64); err == nil && f < 100 {
			a.Inc = uint8(f)
		}
	}
	on(h == "via_ferrata", fFerrata)
	a.Class = uint8(slices.Index(classNames, h) + 1)
	return
}

var classNames = []string{"motorway", "motorway_link", "trunk", "trunk_link", "primary", "primary_link", "secondary", "secondary_link", "tertiary", "tertiary_link", "unclassified", "residential", "living_street", "service", "track", "path", "footway", "cycleway", "pedestrian", "steps", "bridleway", "road"}

type RouteOpt struct {
	prof                                int
	exclude, avoid, prefer              uint32
	avoidK, preferK                     float64
	height, width, length, weight, axle uint8
	maxSpeed, speedK                    float64 // strop v km/h, násobek rychlosti chůze nebo jízdy
	hills                               float64 // 0 až 10
	bike                                string
	wheel, hgv                          bool
	kind                                string // fastest, shortest, balanced
	areas                               []circle
	ways                                map[int64]bool
	dirBlock                            map[int64]int8    // časová jednosměrka: 1 zakázáno po směru cesty, -1 proti
	speedCap                            map[int64]float64 // časově snížená rychlost v km/h
	mode                                string            // profil: stroller, running, ferrata… (profiles.go)
	sacMax, mtbMax                      uint8             // nejvyšší povolená obtížnost stezky a mtb:scale (pořadí od 1)
	marked                              bool              // přednost značeným turistickým trasám
	seen                                map[int64]float64 // postih pro alternativní trasy
	floor                               float64           // nejmenší možný poměr ceny k výchozímu času
	active                              bool
}
type circle struct {
	p Pt
	r float64
}

var topSpeed = [3]float64{125, 19, 5}

// price vrátí cenu pro hledání a skutečný čas v milisekundách. inf = tudy ne.
func (o *RouteOpt) price(speed uint8, lenDm uint32, a *WayAttr, way int64, up, down uint8) (cost, ms float64) {
	if speed == 0 || a.Flags&o.exclude != 0 || o.ways[way] {
		return math.Inf(1), 0
	}
	if o.height > 0 && a.Height > 0 && a.Height < o.height || o.width > 0 && a.Width > 0 && a.Width < o.width || o.length > 0 && a.Length > 0 && a.Length < o.length || o.weight > 0 && a.Weight > 0 && a.Weight < o.weight || o.axle > 0 && a.Axle > 0 && a.Axle < o.axle || o.hgv && a.Flags&fNoHGV != 0 {
		return math.Inf(1), 0
	}
	v, m := float64(speed)*o.speedK, float64(lenDm)/10
	k := 1.0
	if o.mode != "" || o.sacMax > 0 || o.mtbMax > 0 || o.bike == "mtb" {
		nv, mk, no := o.modePrice(v, a)
		if no {
			return math.Inf(1), 0
		}
		v, k = nv, mk
	}
	if o.marked && o.prof == FOOT && !markedWay(way) {
		k *= 1.6
	}
	if o.prof == BIKE {
		switch o.bike {
		case "road":
			if a.Flags&(fUnpaved|fCobble) != 0 || a.Smooth > 3 {
				v, k = v*.5, 3
			}
		case "gravel":
			if a.Flags&fUnpaved != 0 {
				v *= 1.25
			}
		case "mtb":
			if a.Flags&fUnpaved != 0 {
				v *= 1.4
			} else {
				v *= .9
			}
			if a.Flags&(fTrack|fPath) == 0 {
				k = 1.3
			}
		}
	}
	if o.wheel {
		if a.Flags&(fSteps|fNoWheel) != 0 || a.Smooth > 4 {
			return math.Inf(1), 0
		}
		if a.Flags&fWheel == 0 {
			if a.Flags&(fUnpaved|fCobble) != 0 || a.Smooth == 4 {
				k *= 4
			}
			if m > 10 && float64(max(up, down))/m > .08 {
				k *= 5
			}
		}
	}
	if o.maxSpeed > 0 {
		v = min(v, o.maxSpeed)
	}
	if c := o.speedCap[way]; c > 0 {
		v = min(v, c)
	}
	ms = m * 3600 / v
	switch { // čas do kopce: pěšky podle Naismitha, na kole podle výkonu
	case o.prof == FOOT:
		ms += float64(up) * 6000 / o.speedK
	case o.prof == BIKE && o.bike == "ebike":
		ms += float64(up) * 2500
	case o.prof == BIKE:
		ms += float64(up) * 8000 / o.speedK
	}
	switch o.kind {
	case "shortest":
		cost = m * 3600 / topSpeed[o.prof]
	case "balanced":
		cost = ms/2 + m*3600/topSpeed[o.prof]/2
	default:
		cost = ms
	}
	if a.Flags&o.avoid != 0 {
		k *= o.avoidK
	}
	if o.prefer != 0 && a.Flags&o.prefer == 0 {
		k *= o.preferK
	}
	if o.hills > 0 {
		cost += float64(up) * o.hills * []float64{1500, 9000, 9000}[o.prof]
	}
	if p := o.seen[way]; p > 0 {
		k *= p
	}
	return cost * k, ms
}
func (o *RouteOpt) edgeCost(n *Net, v uint32, e *Edge, dir int) uint32 {
	sp, up, down := e.F[o.prof], e.Up, e.Down
	if dir == 1 {
		sp, up, down = e.B[o.prof], e.Down, e.Up
	}
	l := n.leaves[v>>localBits]
	if b := o.dirBlock[l.ways[e.Way]]; b != 0 {
		if fwd := (e.I < e.J) == (dir == 0); fwd == (b == 1) {
			return inf
		}
	}
	c, _ := o.price(sp, e.Len, &l.attr[e.Way], l.ways[e.Way], up, down)
	if c >= inf {
		return inf
	}
	if len(o.areas) > 0 && e.To != inf {
		a, b := n.pt(v), n.pt(e.To)
		for _, x := range o.areas {
			if d, _ := segDist(x.p, a, b); d < x.r {
				return inf
			}
		}
	}
	return uint32(math.Ceil(c))
}

// routeOpts přečte parametry. Bez nich se použije rychlé předpočítané hledání.
func (p Params) routeOpts(prof int) (o *RouteOpt, err error) {
	o = &RouteOpt{prof: prof, speedK: 1, avoidK: 6, preferK: 1.8, kind: "fastest", bike: "city"}
	if pr := presetOf(p.Get("profile")); pr != nil && pr.apply != nil {
		pr.apply(o)
		o.active = true
	}
	pre := *o // rozměry a rychlost z profilu platí, pokud je parametry nepřepíšou
	flags := func(k string, m map[string]uint32, to *uint32) {
		for _, v := range strings.Split(p.Get(k), ",") {
			if v = strings.TrimSpace(v); v == "" {
				continue
			}
			f, ok := m[v]
			if !ok && err == nil {
				ks := make([]string, 0, len(m))
				for n := range m {
					ks = append(ks, n)
				}
				slices.Sort(ks)
				err = bad("%s nezná „%s“, umí %s", k, v, strings.Join(ks, ", "))
			}
			*to |= f
			o.active = true
		}
	}
	flags("exclude", avoidFlags, &o.exclude)
	flags("avoid", avoidFlags, &o.avoid)
	flags("prefer", preferFlags, &o.prefer)
	num := func(k string, lo, hi float64) (f float64) {
		if p.Get(k) != "" && err == nil {
			if f, err = p.num(k, 0, lo, hi); err == nil {
				o.active = true
			}
		}
		return
	}
	dim := func(k string, hi, unit float64) uint8 { return uint8(min(255, math.Ceil(num(k, 0, hi)*unit-1e-6))) }
	o.height, o.width, o.length = dim("height", 10, 10), dim("width", 10, 10), dim("length", 60, 2)
	o.weight, o.axle = dim("weight", 100, 2), dim("axle_load", 40, 2)
	if o.maxSpeed = num("max_speed", 3, 200); err != nil {
		return
	}
	for _, x := range []struct{ v, d *uint8 }{{&o.height, &pre.height}, {&o.width, &pre.width}, {&o.length, &pre.length}, {&o.weight, &pre.weight}, {&o.axle, &pre.axle}} {
		if *x.v == 0 {
			*x.v = *x.d
		}
	}
	if o.maxSpeed == 0 {
		o.maxSpeed = pre.maxSpeed
	}
	if v := num("sac_max", 1, 6); v > 0 {
		if prof != FOOT {
			return nil, bad("sac_max platí pro pěší profily")
		}
		o.sacMax = uint8(v) + 1
		if o.mode == "" && o.sacMax > 3 {
			o.mode = "mountain"
		}
	}
	if v := p.Get("mtb_max"); v != "" {
		f, e := p.num("mtb_max", 0, 0, 6)
		if e != nil || prof != BIKE {
			return nil, bad("mtb_max je 0 až 6 a platí pro kolo")
		}
		o.mtbMax, o.active = uint8(f)+1, true
	}
	if p.Get("marked") == "true" {
		if prof != FOOT {
			return nil, bad("marked platí pro pěší profily")
		}
		o.marked, o.active = true, true
	}
	if v := num("speed", 1, 60); v > 0 {
		base := map[int]float64{BIKE: 17, FOOT: 5}[prof]
		if base == 0 {
			return nil, bad("speed je pro kolo a pěší, u auta použij max_speed")
		}
		o.speedK = v / base
	}
	o.hills = num("hills", 0, 10)
	if err != nil {
		return
	}
	if v := p.Get("type"); v != "" {
		if !slices.Contains([]string{"fastest", "shortest", "balanced"}, v) {
			return nil, bad("type je fastest, shortest nebo balanced")
		}
		o.kind, o.active = v, o.active || v != "fastest"
	}
	if v := p.Get("bike"); v != "" && v != o.bike {
		if prof != BIKE || !slices.Contains([]string{"city", "road", "gravel", "mtb", "ebike"}, v) {
			return nil, bad("bike je city, road, gravel, mtb nebo ebike a platí pro profile=bike")
		}
		o.bike, o.active = v, true
		if v == "ebike" && p.Get("speed") == "" {
			o.speedK = 1.25
		}
	}
	if p.Get("wheelchair") == "true" {
		if prof != FOOT {
			return nil, bad("wheelchair platí pro profile=foot")
		}
		o.wheel, o.active = true, true
		if p.Get("speed") == "" {
			o.speedK = .8
		}
	}
	if p.Get("hgv") == "true" {
		if prof != CAR {
			return nil, bad("hgv platí pro profile=car")
		}
		o.hgv, o.active = true, true
		if o.maxSpeed == 0 || o.maxSpeed > 80 {
			o.maxSpeed = 80
		}
	}
	if v := p.Get("avoid_areas"); v != "" {
		for _, x := range strings.Split(v, ";") {
			f := strings.Split(x, ",")
			var a [3]float64
			for i := range a {
				var e error
				if len(f) != 3 {
					return nil, bad("avoid_areas má tvar šířka,délka,poloměr v metrech;…")
				}
				if a[i], e = strconv.ParseFloat(strings.TrimSpace(f[i]), 64); e != nil || math.IsNaN(a[i]) {
					return nil, bad("avoid_areas má tvar šířka,délka,poloměr v metrech;…")
				}
			}
			if a[2] <= 0 || a[2] > 100000 || len(o.areas) >= 20 {
				return nil, bad("avoid_areas: nejvýš 20 kruhů s poloměrem do 100 000 m")
			}
			o.areas, o.active = append(o.areas, circle{mkPt(a[0], a[1]), a[2]}), true
		}
	}
	if v := p.Get("avoid_ways"); v != "" {
		o.ways = map[int64]bool{}
		for _, x := range strings.Split(v, ",") {
			id, e := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
			if e != nil || len(o.ways) >= 500 {
				return nil, bad("avoid_ways je seznam nejvýš 500 čísel cest")
			}
			o.ways[id], o.active = true, true
		}
	}
	o.bound()
	return
}

// bound určí, kolikrát nejvýš může být cena nižší než předpočítaný čas.
func (o *RouteOpt) bound() {
	f := 1 / max(1, o.speedK)
	if o.prof == BIKE {
		f /= map[string]float64{"mtb": 1.4, "gravel": 1.25}[o.bike] + map[bool]float64{true: 1}[o.bike != "mtb" && o.bike != "gravel"]
	}
	if o.speedK < 1 {
		f = min(1, f)
	}
	switch { // základní síť tyto úseky skoro zakazuje (1 km/h), profil je projde rychleji
	case o.mode == "ferrata" || o.mode == "mountain":
		f = min(f, 1/3.5)
	case o.mode == "snowshoe":
		f = min(f, 1/5.0)
	case o.bike == "mtb":
		f = min(f, 1/7.0)
	case o.mode == "motorcycle":
		f = min(f, 1/1.05)
	}
	o.floor = f * .9999
}

// ---- Dolní odhad zbývající cesty z předpočítaných buněk, počítaný jen tam, kam hledání opravdu dojde
type potential struct {
	q    *search
	prof int
	cell [levels3 + 1]map[uint32][]uint32
	leaf map[uint32][]uint32
	top  uint64
	h    heap
}

func newPotential(n *Net, prof int, to []seed) *potential {
	p := &potential{q: newSearch(n, prof), prof: prof, leaf: map[uint32][]uint32{}}
	for _, s := range to {
		p.q.touch(s.v)
	}
	p.q.start(1, to)
	for l := 1; l <= levels3; l++ {
		p.cell[l] = map[uint32][]uint32{}
	}
	return p
}

// settled dopočítá zpětné hledání tak daleko, aby hodnoty všech vrcholů byly konečné.
func (p *potential) settled(vs []uint32) []uint32 {
	out := make([]uint32, len(vs))
	for i, v := range vs {
		for {
			d := p.q.lab[1].get(v).d
			if d != inf && uint64(d) <= p.top || len(p.q.h[1]) == 0 {
				out[i] = d
				break
			}
			if _, d, ok := p.q.step(1, false); ok {
				p.top = uint64(d)
			}
		}
	}
	return out
}

// border vrátí vzdálenosti okrajových vrcholů buňky k cíli.
func (p *potential) border(l int, c uint32) []uint32 {
	if d, ok := p.cell[l][c]; ok {
		return d
	}
	n := p.q.n
	var d []uint32
	if l == levels3 || p.q.mark[l+1][c>>(shift[l+1]-shift[l])] {
		d = p.settled(n.cells[l][c].v)
	} else {
		up := c >> (shift[l+1] - shift[l])
		in := n.inner(l+1, int(up))
		dist := in.back(p.prof, n.cells[l+1][up].v, p.border(l+1, up), &p.h)
		for k, kid := range in.kids { // sourozenci se počítají zároveň
			p.cell[l][up<<(shift[l+1]-shift[l])+uint32(k)] = dist[in.base[k] : in.base[k]+len(kid.v)]
		}
		return p.cell[l][c]
	}
	p.cell[l][c] = d
	return d
}
func (p *potential) at(v uint32) uint32 {
	k := v >> localBits
	d, ok := p.leaf[k]
	if !ok {
		n := p.q.n
		if p.q.mark[1][k] {
			vs := make([]uint32, len(n.leaves[k].pts))
			for i := range vs {
				vs[i] = k<<localBits | uint32(i)
			}
			d = p.settled(vs)
		} else {
			d = n.inner(1, int(k)).back(p.prof, n.cells[1][k].v, p.border(1, k), &p.h)
		}
		p.leaf[k] = d
	}
	return d[v&(1<<localBits-1)]
}

// back je zpětný Dijkstra uvnitř buňky s více začátky a jejich počátečními vzdálenostmi.
func (in *inner) back(p int, vs, ds []uint32, h *heap) []uint32 {
	dist := make([]uint32, in.size)
	for i := range dist {
		dist[i] = inf
	}
	*h = (*h)[:0]
	for i, v := range vs {
		if ds[i] != inf {
			x := in.index(v)
			dist[x] = min(dist[x], ds[i])
			h.push(hitem{uint64(ds[i]), uint32(x)})
		}
	}
	for len(*h) > 0 {
		t := h.pop()
		u, d := int(t.v), uint32(t.k)
		if d > dist[u] {
			continue
		}
		relax := func(to int, w uint32) {
			if w != inf && d+w < dist[to] {
				dist[to] = d + w
				h.push(hitem{uint64(d + w), uint32(to)})
			}
		}
		if in.l == 1 {
			lf := in.n.leaves[in.i]
			for k := lf.first[u]; k < lf.first[u+1]; k++ {
				if e := &lf.edges[k]; e.To != inf && int(e.To>>localBits) == in.i {
					relax(int(e.To&(1<<localBits-1)), cost(e, p, 1))
				}
			}
			continue
		}
		k := len(in.base) - 1
		for in.base[k] > u || len(in.kids[k].v) == 0 {
			k--
		}
		m, j := len(in.kids[k].v), u-in.base[k]
		for i := 0; i < m; i++ {
			relax(in.base[k]+i, in.kids[k].d[p][i*m+j])
		}
		for i := range in.cross[u] {
			relax(int(in.cross[u][i].To), cost(&in.cross[u][i], p, 1))
		}
	}
	return dist
}

// custom najde nejlepší trasu podle přání. Vrací cenu, hrany a krajní vrcholy stejně jako route.
func (n *Net) custom(o *RouteOpt, a, b []seed, deadline time.Time) (uint32, []hop, uint32, uint32, int, error) {
	pot := newPotential(n, o.prof, b)
	defer pool.Put(pot.q)
	q := newSearch(n, o.prof)
	defer pool.Put(q)
	goal := map[uint32]uint32{}
	for _, s := range b {
		if c, ok := goal[s.v]; !ok || s.cost < c {
			goal[s.v] = s.cost
		}
	}
	// U nejkratší trasy je lepším odhadem vzdušná čára, předpočítané časy o délce moc neříkají.
	byLen := o.kind != "fastest"
	var ends []Pt
	for _, s := range b {
		ends = append(ends, n.pt(s.v))
	}
	h := func(v uint32) uint64 {
		d := pot.at(v)
		if d == inf {
			return math.MaxUint64
		}
		x := float64(d) * o.floor
		if byLen {
			m := math.Inf(1)
			for _, e := range ends {
				m = min(m, distM(n.pt(v), e))
			}
			x = m * 3600 / topSpeed[o.prof] * .995
			if o.kind == "balanced" { // polovina ceny je čas, ten může být kratší než výchozí
				x *= (1 + o.floor) / 2
			}
		}
		return uint64(x)
	}
	push := func(v, par, d uint32) {
		l := q.lab[0].get(v)
		if d < l.d {
			e := h(v)
			if e == math.MaxUint64 {
				return
			}
			l = q.lab[0].get(v)
			l.d, l.par = d, par
			q.h[0].push(hitem{uint64(d) + e, v})
		}
	}
	for _, s := range a {
		push(s.v, inf, s.cost)
	}
	best, end := uint32(inf), uint32(inf)
	closed := map[uint32]uint32{}
	for len(q.h[0]) > 0 {
		t := q.h[0].pop()
		if t.k >= uint64(best) {
			break
		}
		v := t.v
		d := q.lab[0].get(v).d
		if c, ok := closed[v]; ok && c <= d {
			continue
		}
		closed[v] = d
		if q.Work++; q.Work&4095 == 0 && time.Now().After(deadline) {
			return inf, nil, 0, 0, q.Work, errTimeout
		}
		if c, ok := goal[v]; ok && d+c < best {
			best, end = d+c, v
		}
		es := n.out(v)
		for i := range es {
			if es[i].To == inf {
				continue
			}
			if w := o.edgeCost(n, v, &es[i], 0); w != inf {
				push(es[i].To, v, d+w)
			}
		}
	}
	if best == inf {
		return inf, nil, 0, 0, q.Work, nil
	}
	var seq []hop
	first := end
	for v := end; ; {
		l := *q.lab[0].get(v)
		if l.par == inf {
			first = v
			break
		}
		es, pick, bw := n.out(l.par), -1, uint32(inf)
		for i := range es {
			if es[i].To == v {
				if w := o.edgeCost(n, l.par, &es[i], 0); w < bw {
					pick, bw = i, w
				}
			}
		}
		seq = append(seq, hop{l.par, v, es[pick]})
		v = l.par
	}
	slices.Reverse(seq)
	return best, seq, first, end, q.Work, nil
}
