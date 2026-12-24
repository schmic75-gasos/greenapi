package main

import (
	cheap "container/heap"
	"log"
	"math"
	"slices"
	"sync/atomic"
	"time"
)

// ---- Malé samostatné sítě pro lodě (řeky a kanály) a běžky (stopy piste:type=nordic).
// Tyto cesty v silniční síti nejsou, a kvůli pár tisícům kilometrů se nevyplatí přidávat do předpočítaných buněk
// další profily. Síť je v paměti, hledá se obyčejným A* se vzdušnou čarou.

type altEdge struct {
	to   int32
	m    float32
	way  int32 // pořadí v ways
	fwd  bool  // po směru cesty (u řek po proudu)
	flag uint8
}

const (
	aCanal     uint8 = 1 << iota
	aNoMotor         // motorboat=no
	aNoCanoe         // canoe=no, boat=no
	aBackcount       // běžky: neupravená stopa
	aSkate           // upraveno i pro bruslení
)

type altNet struct {
	kind  string // water, ski
	pts   []Pt
	ele   []float32 // jen běžky, NaN = neznámo
	off   []int32   // hrany uzlu i jsou edges[off[i]:off[i+1]]
	edges []altEdge
	ways  []int64
	names []string
	obst  map[int32]string // jez, přehrada, plavební komora, vodopád
	grid  map[[2]int32][]int32
	built time.Time
}

var waterNet, skiNet atomic.Pointer[altNet]

func gridKey(p Pt) [2]int32 { return [2]int32{p.Lat / 100000, p.Lon / 100000} } // asi 1 km

func (s *Store) buildAlt(kind string) *altNet {
	t0 := time.Now()
	type wy struct {
		id   int64
		refs []int64
		pts  []Pt
		name string
		flag uint8
	}
	var ws []wy
	obstNodes := map[int64]string{}
	s.mu.RLock()
	if kind == "water" {
		s.Scan(&Scan{Types: 1 << WAY, Filters: []*Filter{{K: "waterway", Op: "~", V: "^(river|canal)$"}}}, func(h *Hit) bool {
			o := h.Obj()
			if t := o.Get("tunnel"); t == "culvert" || t == "yes" || o.Get("intermittent") == "yes" {
				return true
			}
			w := wy{id: o.ID, refs: o.Refs, pts: o.Pts, name: o.Get("name")}
			if o.Get("waterway") == "canal" {
				w.flag |= aCanal
			}
			if o.Get("motorboat") == "no" || o.Get("motor_vehicle") == "no" {
				w.flag |= aNoMotor
			}
			if o.Get("canoe") == "no" || o.Get("boat") == "no" {
				w.flag |= aNoCanoe | aNoMotor
			}
			ws = append(ws, w)
			return true
		})
		s.Scan(&Scan{Types: 1 << NODE, Filters: []*Filter{{K: "waterway", Op: "~", V: "^(weir|dam|lock_gate|waterfall)$"}}}, func(h *Hit) bool {
			obstNodes[h.ID] = h.Obj().Get("waterway")
			return true
		})
		s.Scan(&Scan{Types: 1 << WAY, Filters: []*Filter{{K: "waterway", Op: "~", V: "^(weir|dam)$"}}}, func(h *Hit) bool {
			o := h.Obj()
			for _, r := range o.Refs {
				obstNodes[r] = o.Get("waterway")
			}
			return true
		})
	} else {
		s.Scan(&Scan{Types: 1 << WAY, Filters: []*Filter{{K: "piste:type", Op: "=", V: "nordic"}}}, func(h *Hit) bool {
			o := h.Obj()
			w := wy{id: o.ID, refs: o.Refs, pts: o.Pts, name: first(o, "piste:name", "name")}
			switch o.Get("piste:grooming") {
			case "backcountry", "scooter":
				w.flag |= aBackcount
			case "classic+skating", "skating":
				w.flag |= aSkate
			}
			ws = append(ws, w)
			return true
		})
		// běžecké okruhy bývají relace route=piste, jejich cesty tag piste:type samy nemají
		inRel := map[int64]bool{}
		s.Scan(&Scan{Types: 1 << REL, Filters: []*Filter{{K: "route", Op: "=", V: "piste"}, {K: "piste:type", Op: "=", V: "nordic"}}}, func(h *Hit) bool {
			for _, m := range h.Obj().Mem {
				if m.T == WAY {
					inRel[m.ID] = true
				}
			}
			return true
		})
		have := map[int64]bool{}
		for _, w := range ws {
			have[w.id] = true
		}
		for id := range inRel {
			if !have[id] {
				if o := s.Get(WAY, id); o != nil {
					ws = append(ws, wy{id: o.ID, refs: o.Refs, pts: o.Pts, name: first(o, "piste:name", "name")})
				}
			}
		}
	}
	s.mu.RUnlock()
	n := &altNet{kind: kind, obst: map[int32]string{}, grid: map[[2]int32][]int32{}, built: t0}
	idx := map[int64]int32{}
	node := func(id int64, p Pt) int32 {
		if i, ok := idx[id]; ok {
			return i
		}
		i := int32(len(n.pts))
		idx[id] = i
		n.pts = append(n.pts, p)
		if k, ok := obstNodes[id]; ok {
			n.obst[i] = k
		}
		return i
	}
	type pe struct {
		from int32
		e    altEdge
	}
	var all []pe
	for _, w := range ws {
		wi := int32(len(n.ways))
		n.ways, n.names = append(n.ways, w.id), append(n.names, w.name)
		prev := int32(-1)
		for i, r := range w.refs {
			if i >= len(w.pts) || w.pts[i].Lat == noCoord {
				prev = -1
				continue
			}
			v := node(r, w.pts[i])
			if prev >= 0 && prev != v {
				m := float32(distM(n.pts[prev], n.pts[v]))
				all = append(all, pe{prev, altEdge{v, m, wi, true, w.flag}}, pe{v, altEdge{prev, m, wi, false, w.flag}})
			}
			prev = v
		}
	}
	slices.SortFunc(all, func(a, b pe) int { return int(a.from - b.from) })
	n.off = make([]int32, len(n.pts)+1)
	n.edges = make([]altEdge, len(all))
	for i, x := range all {
		n.edges[i] = x.e
		n.off[x.from+1]++
	}
	for i := 1; i < len(n.off); i++ {
		n.off[i] += n.off[i-1]
	}
	for i, p := range n.pts {
		k := gridKey(p)
		n.grid[k] = append(n.grid[k], int32(i))
	}
	if kind == "ski" {
		n.ele = make([]float32, len(n.pts))
		for i, p := range n.pts {
			n.ele[i] = float32(math.NaN())
			if s.dem != nil {
				n.ele[i] = float32(s.dem.at(p))
			}
		}
	}
	log.Printf("síť %s: %d cest, %d uzlů, %d překážek za %s", kind, len(n.ways), len(n.pts), len(n.obst), time.Since(t0).Round(time.Millisecond))
	return n
}

func (s *Store) keepAlt() {
	for {
		waterNet.Store(s.buildAlt("water"))
		skiNet.Store(s.buildAlt("ski"))
		time.Sleep(24 * time.Hour)
		if s.paused.Load() {
			return
		}
	}
}

// nearest: nejbližší uzel sítě do maxM metrů
func (n *altNet) nearest(p Pt, maxM float64) (int32, float64) {
	best, bd := int32(-1), maxM
	k := gridKey(p)
	r := int32(math.Ceil(maxM/1000)) + 1
	for dy := -r; dy <= r; dy++ {
		for dx := -r; dx <= r; dx++ {
			for _, i := range n.grid[[2]int32{k[0] + dy, k[1] + dx}] {
				if d := distM(p, n.pts[i]); d < bd {
					best, bd = i, d
				}
			}
		}
	}
	return best, bd
}

// cost: čas v sekundách na hraně pro daný druh plavidla nebo běžky. inf = tudy ne.
func (n *altNet) cost(from int32, e *altEdge, mode string) float64 {
	m := float64(e.m)
	switch mode {
	case "boat", "motorboat":
		down, up, canal := 7.0, 3.0, 5.0
		if mode == "motorboat" {
			if e.flag&aNoMotor != 0 {
				return math.Inf(1)
			}
			down, up, canal = 14, 11, 9
		} else if e.flag&aNoCanoe != 0 {
			return math.Inf(1)
		}
		v := up
		if e.flag&aCanal != 0 {
			v = canal
		} else if e.fwd {
			v = down
		}
		t := m * 3.6 / v
		switch n.obst[e.to] { // překážka v uzlu, kam se vplouvá
		case "weir":
			if mode == "motorboat" {
				return math.Inf(1)
			}
			t += 600 // přenesení lodi
		case "dam", "waterfall":
			if mode == "motorboat" {
				return math.Inf(1)
			}
			t += 1800
		case "lock_gate":
			t += 900
		}
		return t
	default: // běžky
		v := 10.0
		if e.flag&aBackcount != 0 {
			v = 6
		}
		t := m * 3.6 / v
		if a, b := n.ele[from], n.ele[e.to]; !math.IsNaN(float64(a)) && !math.IsNaN(float64(b)) {
			if d := float64(b - a); d > 0 {
				t += d * 8 // do kopce: asi 8 s na výškový metr
			} else if m > 0 && -d/m > .03 {
				t *= .75 // z kopce jede rychleji
			}
		}
		return t
	}
}

type altItem struct {
	v    int32
	f, g float64
}
type altHeap []altItem

func (h altHeap) Len() int           { return len(h) }
func (h altHeap) Less(i, j int) bool { return h[i].f < h[j].f }
func (h altHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *altHeap) Push(x any)        { *h = append(*h, x.(altItem)) }
func (h *altHeap) Pop() any          { o := *h; x := o[len(o)-1]; *h = o[:len(o)-1]; return x }

// route: A* mezi dvěma uzly. Vrací uzly a hrany cesty, čas a délku.
func (n *altNet) route(a, b int32, mode string, deadline time.Time) (path []int32, edges []*altEdge, sec, m float64, ok bool) {
	vmax := map[string]float64{"boat": 7, "motorboat": 14, "ski": 13.4}[mode]
	h := func(v int32) float64 { return distM(n.pts[v], n.pts[b]) * 3.6 / vmax }
	dist := map[int32]float64{a: 0}
	par := map[int32]int32{}
	pe := map[int32]*altEdge{}
	q := &altHeap{{a, h(a), 0}}
	for steps := 0; q.Len() > 0; steps++ {
		x := cheap.Pop(q).(altItem)
		if x.g > dist[x.v] {
			continue
		}
		if x.v == b {
			break
		}
		if steps&4095 == 0 && time.Now().After(deadline) {
			return nil, nil, 0, 0, false
		}
		for i := n.off[x.v]; i < n.off[x.v+1]; i++ {
			e := &n.edges[i]
			c := n.cost(x.v, e, mode)
			if math.IsInf(c, 1) {
				continue
			}
			g := x.g + c
			if d, seen := dist[e.to]; !seen || g < d {
				dist[e.to], par[e.to], pe[e.to] = g, x.v, e
				cheap.Push(q, altItem{e.to, g + h(e.to), g})
			}
		}
	}
	if _, reached := dist[b]; !reached {
		return nil, nil, 0, 0, false
	}
	for v := b; v != a; v = par[v] {
		path, edges = append(path, v), append(edges, pe[v])
		m += float64(pe[v].m)
	}
	path = append(path, a)
	slices.Reverse(path)
	slices.Reverse(edges)
	return path, edges, dist[b], m, true
}

// altRoute: trasa pro loď nebo běžky ve stejném tvaru odpovědi jako /v1/route.
func (sv *Server) altRoute(p Params, pts []Pt, pr *Preset, depart time.Time, gf string, gpx, withElev bool) (any, error) {
	n := waterNet.Load()
	what := "řeky a kanály"
	if pr.Special == "ski" {
		n, what = skiNet.Load(), "běžecké stopy"
	}
	if n == nil {
		return nil, notReady("síť pro " + what + " se ještě připravuje, zkus to za chvíli")
	}
	maxSnap := map[string]float64{"ski": 1500}[pr.Special]
	if maxSnap == 0 {
		maxSnap = 3000
	}
	var nodes []int32
	for i, q := range pts {
		v, d := n.nearest(q, maxSnap)
		if v < 0 {
			return nil, apiErr{code: 404, msg: "bod " + itoa(int64(i+1)) + " je dál než " + itoa(int64(maxSnap)) + " m od " + what, kind: "no_road"}
		}
		_ = d
		nodes = append(nodes, v)
	}
	var geom []Pt
	var legs []routeLeg
	total, dist := 0.0, 0.0
	var portages []map[string]any
	for i := 1; i < len(nodes); i++ {
		path, es, sec, m, ok := n.route(nodes[i-1], nodes[i], pr.Special, time.Now().Add(10*time.Second))
		if !ok {
			return nil, apiErr{code: 404, msg: "po " + what + " mezi body nevede souvislá cesta", kind: "no_route"}
		}
		var steps []any
		lastName := ""
		for k, v := range path {
			if len(geom) > 0 && k == 0 {
				continue
			}
			geom = append(geom, n.pts[v])
		}
		for k, e := range es {
			if name := n.names[e.way]; name != lastName && name != "" {
				steps = append(steps, map[string]any{"name": name, "lat": float64(n.pts[path[k]].Lat) / 1e7, "lon": float64(n.pts[path[k]].Lon) / 1e7})
				lastName = name
			}
			if o := n.obst[e.to]; o != "" {
				portages = append(portages, map[string]any{"type": o, "lat": float64(n.pts[e.to].Lat) / 1e7, "lon": float64(n.pts[e.to].Lon) / 1e7})
			}
		}
		rl := routeLeg{Distance: round(m, 1), Duration: round(sec, 1)}
		if p.Get("steps") != "false" {
			rl.Steps = steps
		}
		legs = append(legs, rl)
		total, dist = total+sec, dist+m
	}
	x := routeOut{Distance: round(dist, 1), Duration: round(total, 1), Legs: legs}
	x.Arrive = depart.Add(time.Duration(total * float64(time.Second))).Format("2006-01-02T15:04")
	if withElev && sv.s.dem != nil {
		x.Elev, x.Up, x.Down = sv.s.profile(geom)
	}
	if gpx {
		return rawBody{"application/gpx+xml; charset=utf-8", sv.s.routeGPX(pts, geom, pr.Name, x)}, nil
	}
	out := map[string]any{"profile": pr.Name, "attribution": attribution, "distance_m": x.Distance, "duration_s": x.Duration, "arrive": x.Arrive, "legs": x.Legs}
	switch gf {
	case "", "geojson":
		out["geometry"] = lineString(geom)
	case "polyline":
		out["geometry"] = polyline(geom, 1e5)
	case "polyline6":
		out["geometry"] = polyline(geom, 1e6)
	}
	if x.Elev != nil {
		out["elevation"], out["climb_m"], out["descent_m"] = x.Elev, x.Up, x.Down
	}
	if len(portages) > 0 {
		out["obstacles"] = portages // jezy (přenesení lodi), přehrady, plavební komory
	}
	return out, nil
}
