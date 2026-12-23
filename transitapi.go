package main

import (
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type tPlace struct {
	ID       uint32  `json:"stop_id,omitempty"`
	Name     string  `json:"name,omitempty"`
	Platform string  `json:"platform,omitempty"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	Time     string  `json:"time,omitempty"`
}
type tLegOut struct {
	Mode       string   `json:"mode"`
	Line       string   `json:"line,omitempty"`
	LineName   string   `json:"line_name,omitempty"`
	Trip       string   `json:"trip,omitempty"`
	Headsign   string   `json:"headsign,omitempty"`
	Agency     string   `json:"agency,omitempty"`
	Night      bool     `json:"night,omitempty"`
	Substitute bool     `json:"substitute,omitempty"`
	From       tPlace   `json:"from"`
	To         tPlace   `json:"to"`
	Duration   int32    `json:"duration_s"`
	Distance   float64  `json:"distance_m,omitempty"`
	Stops      []tPlace `json:"stops,omitempty"`
	Geometry   any      `json:"geometry,omitempty"`
}
type tJourneyOut struct {
	Depart    string    `json:"depart"`
	Arrive    string    `json:"arrive"`
	Duration  int32     `json:"duration_s"`
	Transfers int       `json:"transfers"`
	Walk      float64   `json:"walk_m"`
	Legs      []tLegOut `json:"legs"`
}

func (sv *Server) tt() (*Transit, error) {
	if t := sv.s.transit.Load(); t != nil {
		return t, nil
	}
	return nil, apiErr{code: 503, msg: "jízdní řády se ještě připravují, zkus to za pár minut"}
}
func deg(p Pt) (float64, float64) { return float64(p.Lat) / 1e7, float64(p.Lon) / 1e7 }
func (t *Transit) place(i uint32) tPlace {
	s := &t.stops[i]
	la, lo := deg(s.P)
	return tPlace{ID: t.group(i), Name: t.s(s.Name), Platform: t.s(s.Platform), Lat: la, Lon: lo}
}

// moment převede sekundy od půlnoci dne na místní čas. Posun letního času řeší kalendář.
func (t *Transit) moment(day int, sec int32) string {
	b := t.base
	return time.Date(b.Year(), b.Month(), b.Day()+day, 0, 0, int(sec), 0, zonePrague).Format("2006-01-02T15:04")
}

// when přečte čas dotazu a vrátí den od začátku řádů a sekundy od půlnoci.
func (t *Transit) when(p Params) (day int, sec int32, err error) {
	at := time.Now().In(zonePrague)
	if v := p.Get("time"); v != "" && v != "now" {
		if at, err = time.ParseInLocation("2006-01-02T15:04", v, zonePrague); err != nil {
			return 0, 0, bad("time je now nebo místní čas 2026-12-24T08:00")
		}
	}
	d := time.Date(at.Year(), at.Month(), at.Day(), 12, 0, 0, 0, time.UTC).Sub(time.Date(t.base.Year(), t.base.Month(), t.base.Day(), 12, 0, 0, 0, time.UTC))
	day = int(math.Round(d.Hours() / 24))
	if day < 1 || day > tWords*64-3 {
		return 0, 0, bad("jízdní řády mám od %s do %s", t.base.AddDate(0, 0, 1).Format("2. 1. 2006"), t.base.AddDate(0, 0, tWords*64-3).Format("2. 1. 2006"))
	}
	return day, int32(at.Hour()*3600 + at.Minute()*60 + at.Second()), nil
}
func (p Params) transitOpt() (o *TOpt, walk float64, err error) {
	o = &TOpt{modes: 1<<len(tModes) - 1, maxTime: 24 * 3600}
	if v := p.Get("modes"); v != "" {
		o.modes = 0
		for _, m := range strings.Split(v, ",") {
			i := slices.Index(tModes, strings.TrimSpace(m))
			if i < 0 {
				return nil, 0, bad("modes zná %s", strings.Join(tModes, ", "))
			}
			o.modes |= 1 << i
		}
	}
	tr, e1 := p.num("max_transfers", 4, 0, 6)
	ch, e2 := p.num("transfer_min", 2, 0, 60)
	walk, e3 := p.num("max_walk", 1200, 50, 5000)
	if err = errorsFirst(e1, e2, e3); err != nil {
		return
	}
	if p.Get("max_walk") == "" && o.modes&(mBus|mTram|mMetro|mTrolley) == 0 {
		walk = 3500 // na nádraží bez MHD se chodí dál než na zastávku
	}
	o.rides, o.change = int(tr)+1, int32(ch*60)
	o.wheel, o.noNight = p.Get("wheelchair") == "true", p.Get("night") == "false"
	return
}

// reachStops najde zastávky v docházkové vzdálenosti po skutečných chodnících.
func (sv *Server) reachStops(t *Transit, at Pt, walk float64, back bool, o *TOpt) (out []tAccess, r *Raster, err error) {
	var opt *RouteOpt
	if o.wheel {
		if opt, err = (Params{map[string][]string{"wheelchair": {"true"}}}).routeOpts(FOOT); err != nil {
			return
		}
	}
	if r, err = sv.s.reachableFor(at, FOOT, walk/1.39, back, opt); err != nil {
		return
	}
	for i := range t.stops {
		if s := &t.stops[i]; r.Box.has(s.P) && t.spAt[i] != t.spAt[i+1] {
			if v := r.at(s.P); v != inf && t.serves(uint32(i), o.modes) {
				out = append(out, tAccess{uint32(i), int32(v/1000) + 20})
			}
		}
	}
	return
}

// serves říká, zda na zastávce staví některý ze zvolených prostředků.
func (t *Transit) serves(i, modes uint32) bool {
	for _, x := range t.sp[t.spAt[i]:t.spAt[i+1]] {
		if modes>>modeOf(t.routes[t.pats[x.A].Route].Type)&1 == 1 {
			return true
		}
	}
	return false
}

// twins přidá stejně pojmenované zastávky opodál: nádraží a tramvaj před ním jsou v datech zvlášť.
func (t *Transit) twins(g uint32) (out []tStopOut) {
	n := t.names()
	for k, v := range n {
		if k == g || v == n[g] && distM(t.stops[k].P, t.stops[g].P) < 700 {
			if x, ok := t.groupInfo(k); ok {
				out = append(out, x)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return (out[i].ID == g) != (out[j].ID == g) && out[i].ID == g || (out[i].ID == g) == (out[j].ID == g) && out[i].ID < out[j].ID
	})
	return
}
func (sv *Server) transitPlan(p Params, r *http.Request) (any, error) {
	if err := sv.graphReady(); err != nil {
		return nil, err
	}
	t, err := sv.tt()
	if err != nil {
		return nil, err
	}
	a, err := p.pts("from", 1, 1)
	if err != nil {
		return nil, err
	}
	b, err := p.pts("to", 1, 1)
	if err != nil {
		return nil, err
	}
	o, walk, err := p.transitOpt()
	if err != nil {
		return nil, err
	}
	day, sec, err := t.when(p)
	if err != nil {
		return nil, err
	}
	want, err := p.num("results", 4, 1, 8)
	if err != nil {
		return nil, err
	}
	from, _, e1 := sv.reachStops(t, a[0], walk, false, o)
	to, _, e2 := sv.reachStops(t, b[0], walk, true, o)
	if err = errorsFirst(e1, e2); err != nil {
		return nil, err
	}
	out := map[string]any{"journeys": []tJourneyOut{}, "attribution": attribution, "timetables": "spojenka.cz, CIS JŘ", "timetables_updated": t.Modified}
	if distM(a[0], b[0]) < 5000 { // pěšky je to někdy nejrychlejší
		x, y := sv.s.snap(a[0], FOOT, 2000), sv.s.snap(b[0], FOOT, 2000)
		if x != nil && y != nil {
			if l, err := sv.s.leg(x, y, FOOT); err == nil {
				out["walk_only"] = map[string]any{"distance_m": round(l.M, 0), "duration_s": round(l.Sec, 0)}
			}
		}
	}
	if len(from) == 0 || len(to) == 0 {
		out["note"] = map[bool]string{true: "v okolí začátku", false: "v okolí cíle"}[len(from) == 0] + " není žádná vhodná zastávka, zkus delší chůzi (max_walk) nebo jiné dopravní prostředky"
		return out, nil
	}
	dir := int32(1)
	if p.Get("arrive") == "true" {
		dir = -1
	}
	geo := p.Get("geometry") != "none"
	list := []tJourneyOut{}
	for _, j := range t.plan(from, to, sec, day, dir, o, int(want)) {
		x := tJourneyOut{Depart: t.moment(day, j.dep), Arrive: t.moment(day, j.arr), Duration: j.arr - j.dep, Transfers: len(j.rides) - 1}
		foot := func(p1, p2 Pt, f, g tPlace, start, dur int32) {
			l := tLegOut{Mode: "walk", From: f, To: g, Duration: dur, Distance: round(distM(p1, p2)*1.3, 0)}
			l.From.Time, l.To.Time = t.moment(day, start), t.moment(day, start+dur)
			line := []Pt{p1, p2}
			if distM(p1, p2) > 15 {
				if u, v := sv.s.snap(p1, FOOT, 500), sv.s.snap(p2, FOOT, 500); u != nil && v != nil {
					if w, err := sv.s.leg(u, v, FOOT); err == nil && w.M < 4*l.Distance+300 {
						l.Distance, line = round(w.M, 0), append(append([]Pt{p1}, w.Geom...), p2)
					}
				}
			}
			if geo {
				l.Geometry = lineString(line)
			}
			x.Walk += l.Distance
			x.Legs = append(x.Legs, l)
		}
		n := len(j.rides)
		la, lo := deg(a[0])
		at := t.stops[j.rides[0].from]
		first := j.access.sec + t.between(j.access.stop, j.rides[0].from)
		foot(a[0], at.P, tPlace{Name: "Začátek", Lat: la, Lon: lo}, t.place(j.rides[0].from), j.dep, first)
		for i, r := range j.rides {
			if i > 0 && j.rides[i-1].to != r.from {
				pv := j.rides[i-1].to
				foot(t.stops[pv].P, t.stops[r.from].P, t.place(pv), t.place(r.from), t.arrOf(j.rides[i-1]), t.between(pv, r.from))
			}
			x.Legs = append(x.Legs, t.ride(r, day, geo))
		}
		la, lo = deg(b[0])
		last := j.rides[n-1]
		foot(t.stops[last.to].P, b[0], t.place(last.to), tPlace{Name: "Cíl", Lat: la, Lon: lo}, t.arrOf(last), j.arr-t.arrOf(last))
		list = append(list, x)
	}
	out["journeys"] = list
	if len(list) == 0 {
		out["note"] = "v následujících 24 hodinách jsem spojení nenašel"
	}
	return out, nil
}
func (t *Transit) ride(r tRide, day int, geo bool) tLegOut {
	p := &t.pats[r.pat]
	ro, tr := &t.routes[p.Route], &t.trips[p.Trips+r.trip]
	l := tLegOut{Mode: tModes[modeOf(ro.Type)], Line: t.s(ro.Short), LineName: t.s(ro.Long), Trip: t.s(tr.Short), Headsign: t.s(tr.Head), Agency: t.s(ro.Agency), Night: ro.Night == 1, Substitute: ro.Sub == 1}
	if l.Line == "" {
		l.Line = l.Trip
	}
	var line []Pt
	for i := r.board; i <= r.down; i++ {
		s := t.pstop[p.Stops+i]
		x := t.times[p.Times+r.trip*p.NStop+i]
		v := t.place(s)
		v.Time = t.moment(day, int32(x.Arr)+r.off*86400)
		if i == r.board {
			v.Time = t.moment(day, int32(x.Dep)+r.off*86400)
		}
		l.Stops, line = append(l.Stops, v), append(line, t.stops[s].P)
	}
	l.From, l.To, l.Duration = l.Stops[0], l.Stops[len(l.Stops)-1], t.arrOf(r)-t.depOf(r)
	if l.Headsign == "" {
		l.Headsign = t.s(t.stops[t.pstop[p.Stops+p.NStop-1]].Name)
	}
	if geo {
		l.Geometry = lineString(line)
	}
	return l
}

type tStopOut struct {
	ID    uint32   `json:"stop_id"`
	Name  string   `json:"name"`
	Lat   float64  `json:"lat"`
	Lon   float64  `json:"lon"`
	Modes []string `json:"modes"`
	Dist  *float64 `json:"distance_m,omitempty"`
}

// groupInfo popíše celou zastávku nebo stanici se všemi stanovišti.
func (t *Transit) groupInfo(g uint32) (x tStopOut, used bool) {
	la, lo := deg(t.stops[g].P)
	x = tStopOut{ID: g, Name: t.s(t.stops[g].Name), Lat: la, Lon: lo, Modes: []string{}}
	mask := 0
	for _, i := range t.kids[g] {
		for _, l := range t.sp[t.spAt[i]:t.spAt[i+1]] {
			mask |= 1 << modeOf(t.routes[t.pats[l.A].Route].Type)
		}
	}
	for i, m := range tModes {
		if mask>>i&1 == 1 {
			x.Modes = append(x.Modes, m)
		}
	}
	return x, mask != 0
}

var stopNames sync.Map // *Transit → názvy bez diakritiky podle stanic

func (t *Transit) names() map[uint32]string {
	if v, ok := stopNames.Load(t); ok {
		return v.(map[uint32]string)
	}
	m := map[uint32]string{}
	for g := range t.kids {
		m[g] = " " + norm(t.s(t.stops[g].Name))
	}
	stopNames.Clear()
	stopNames.Store(t, m)
	return m
}
func (t *Transit) find(q string, lim int) (out []tStopOut) {
	ws := tokens(q)
	type hit struct {
		g uint32
		s float64
	}
	var l []hit
	for g, n := range t.names() {
		s, all := 0.0, true
		for _, w := range ws {
			i := strings.Index(n, " "+w)
			if i < 0 {
				all = false
				break
			}
			if i == 0 {
				s += 2
			}
		}
		if all && len(ws) > 0 {
			if strings.TrimSpace(n) == strings.Join(ws, " ") {
				s += 10
			}
			c := 0 // větší uzly napřed
			for _, k := range t.kids[g] {
				c += int(t.spAt[k+1] - t.spAt[k])
			}
			l = append(l, hit{g, s + math.Log10(1+float64(c)) - float64(len(n))/60})
		}
	}
	sort.Slice(l, func(i, j int) bool { return l[i].s > l[j].s || l[i].s == l[j].s && l[i].g < l[j].g })
	for _, h := range l {
		if x, ok := t.groupInfo(h.g); ok {
			if out = append(out, x); len(out) >= lim {
				break
			}
		}
	}
	return
}
func (sv *Server) transitStops(p Params, r *http.Request) (any, error) {
	t, err := sv.tt()
	if err != nil {
		return nil, err
	}
	lim, err := p.num("limit", 20, 1, 1000)
	if err != nil {
		return nil, err
	}
	out := []tStopOut{}
	switch {
	case p.Get("q") != "":
		out = append(out, t.find(p.Get("q"), int(lim))...)
	case p.Get("lat") != "":
		at, err := p.pt("lat", "lon")
		if err != nil {
			return nil, err
		}
		rad, err := p.num("radius", 800, 10, 20000)
		if err != nil {
			return nil, err
		}
		out = append(out, t.around(at, rad, int(lim))...)
	default:
		b, err := p.box()
		if err != nil {
			return nil, err
		}
		if b == nil {
			return nil, bad("zadej q, bbox nebo lat a lon")
		}
		for g := range t.stops {
			if len(out) < int(lim) && t.stops[g].Parent < 0 && b.has(t.stops[g].P) {
				if x, ok := t.groupInfo(uint32(g)); ok {
					out = append(out, x)
				}
			}
		}
	}
	return map[string]any{"stops": out, "attribution": attribution}, nil
}
func (t *Transit) around(at Pt, rad float64, lim int) (out []tStopOut) {
	b, best := boxAround(Box{at.Lat, at.Lon, at.Lat, at.Lon}, rad), map[uint32]float64{}
	for i := range t.stops {
		if s := &t.stops[i]; t.spAt[i] != t.spAt[i+1] && b.has(s.P) {
			g, d := t.group(uint32(i)), distM(at, s.P)
			if o, ok := best[g]; d <= rad && (!ok || d < o) {
				best[g] = d
			}
		}
	}
	for g, d := range best {
		x, _ := t.groupInfo(g)
		d = round(d, 0)
		x.Dist = &d
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool {
		return *out[i].Dist < *out[j].Dist || *out[i].Dist == *out[j].Dist && out[i].ID < out[j].ID
	})
	return out[:min(lim, len(out))]
}
func (sv *Server) departures(p Params, r *http.Request) (any, error) {
	t, err := sv.tt()
	if err != nil {
		return nil, err
	}
	o, _, err := p.transitOpt()
	if err != nil {
		return nil, err
	}
	day, sec, err := t.when(p)
	if err != nil {
		return nil, err
	}
	lim, err := p.num("limit", 20, 1, 200)
	if err != nil {
		return nil, err
	}
	var groups []tStopOut
	switch {
	case p.Get("stop") != "":
		if id, e := strconv.ParseUint(p.Get("stop"), 10, 32); e == nil && int(id) < len(t.stops) {
			x, _ := t.groupInfo(t.group(uint32(id)))
			groups = []tStopOut{x}
		} else if groups = t.find(p.Get("stop"), 1); groups == nil {
			return nil, apiErr{code: 404, msg: "zastávku „" + p.Get("stop") + "“ neznám"}
		} else {
			groups = t.twins(groups[0].ID)
		}
	default:
		at, err := p.pt("lat", "lon")
		if err != nil {
			return nil, bad("zadej stop nebo lat a lon")
		}
		rad, err := p.num("radius", 250, 10, 2000)
		if err != nil {
			return nil, err
		}
		if groups = t.around(at, rad, 8); groups == nil {
			return nil, apiErr{code: 404, msg: "v okolí není žádná zastávka, zkus větší radius"}
		}
	}
	type dep struct {
		Time     string `json:"time"`
		InMin    int32  `json:"in_min"`
		Mode     string `json:"mode"`
		Line     string `json:"line"`
		Trip     string `json:"trip,omitempty"`
		Headsign string `json:"headsign"`
		Stop     string `json:"stop"`
		Platform string `json:"platform,omitempty"`
		Agency   string `json:"agency,omitempty"`
		Wheel    bool   `json:"wheelchair,omitempty"`
		at       int32
	}
	l := []dep{}
	for _, g := range groups {
		for _, i := range t.kids[g.ID] {
			for _, x := range t.sp[t.spAt[i]:t.spAt[i+1]] {
				q := &t.pats[x.A]
				ro := &t.routes[q.Route]
				if x.B == q.NStop-1 || t.pflag[q.Stops+x.B]&1 != 0 || o.modes>>modeOf(ro.Type)&1 == 0 {
					continue
				}
				for k := int32(-1); k <= 1; k++ {
					want := int64(sec) - int64(k)*86400
					j := uint32(sort.Search(int(q.NTrip), func(a int) bool { return int64(t.times[q.Times+uint32(a)*q.NStop+x.B].Dep) >= want }))
					for n := 0; j < q.NTrip && n < int(lim); j++ {
						v := int32(t.times[q.Times+j*q.NStop+x.B].Dep) + k*86400
						if v > sec+86400 {
							break
						}
						tr := &t.trips[q.Trips+j]
						if !t.active(tr.Service, day+int(k)) || o.wheel && tr.Wheel != 1 {
							continue
						}
						n++
						h := t.s(tr.Head)
						if h == "" {
							h = t.s(t.stops[t.pstop[q.Stops+q.NStop-1]].Name)
						}
						ln := t.s(ro.Short)
						if ln == "" {
							ln = t.s(tr.Short)
						}
						l = append(l, dep{t.moment(day, v), (v - sec) / 60, tModes[modeOf(ro.Type)], ln, t.s(tr.Short), h, t.s(t.stops[i].Name), t.s(t.stops[i].Platform), t.s(ro.Agency), tr.Wheel == 1, v})
					}
				}
			}
		}
	}
	sort.SliceStable(l, func(i, j int) bool { return l[i].at < l[j].at || l[i].at == l[j].at && l[i].Line < l[j].Line })
	return map[string]any{"stops": groups, "departures": l[:min(len(l), int(lim))], "timetables_updated": t.Modified, "attribution": attribution}, nil
}

// transitReach: kam se dá dojet veřejnou dopravou a dojít od zastávky do zadaného času.
func (sv *Server) transitReach(p Params, lim []float64) (*Raster, error) {
	t, err := sv.tt()
	if err != nil {
		return nil, err
	}
	at, err := p.pt("lat", "lon")
	if err != nil {
		return nil, err
	}
	o, walk, err := p.transitOpt()
	if err != nil {
		return nil, err
	}
	day, sec, err := t.when(p)
	if err != nil {
		return nil, err
	}
	top, back := lim[len(lim)-1]*60, p.Get("reverse") == "true"
	walk = min(walk, top*1.39)
	from, near, err := sv.reachStops(t, at, walk, back, o)
	if err != nil {
		return nil, err
	}
	dir := int32(1)
	if back {
		dir = -1
	}
	o.maxTime = int32(top)
	q := t.search(o.rides)
	defer tPool.Put(q)
	start := sec * dir
	t.run(q, from, nil, start, day, dir, o)
	box := near.Box
	type hit struct {
		p Pt
		v int32
	}
	var hits []hit
	for i, b := range q.best {
		if b != tInf && b-start < int32(top) {
			p := t.stops[i].P
			hits = append(hits, hit{p, b - start})
			r := min(walk, float64(int32(top)-(b-start))*1.25/1.35)
			box.union(boxAround(Box{p.Lat, p.Lon, p.Lat, p.Lon}, r))
		}
	}
	cell := max(60, boxSpan(box)/600)
	r := &Raster{o: Pt{box.S, box.W}, Box: box, Reached: len(hits), dy: cell / mPerUnit, dx: cell / mPerUnit / cosLat(box.center().Lat)}
	r.w, r.h = int((float64(box.E)-float64(box.W))/r.dx)+1, int((float64(box.N)-float64(box.S))/r.dy)+1
	r.c = make([]uint32, r.w*r.h)
	for y := 0; y < r.h; y++ {
		for x := 0; x < r.w; x++ {
			r.c[y*r.w+x] = near.at(Pt{box.S + int32((float64(y)+.5)*r.dy), box.W + int32((float64(x)+.5)*r.dx)})
		}
	}
	for _, h := range hits {
		rad := min(walk, (top-float64(h.v))*1.25/1.35)
		cx, cy := (float64(h.p.Lon)-float64(box.W))/r.dx, (float64(h.p.Lat)-float64(box.S))/r.dy
		n := rad / cell
		for y := max(0, int(cy-n)); y <= min(r.h-1, int(cy+n)); y++ {
			for x := max(0, int(cx-n)); x <= min(r.w-1, int(cx+n)); x++ {
				d := math.Hypot(float64(x)+.5-cx, float64(y)+.5-cy) * cell
				if d > max(rad, cell*.8) {
					continue
				}
				if v := uint32((float64(h.v) + d*1.35/1.25) * 1000); v < r.c[y*r.w+x] {
					r.c[y*r.w+x] = v
				}
			}
		}
	}
	return r, nil
}
