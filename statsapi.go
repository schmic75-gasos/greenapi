package main

import (
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Převod vnitřních celých čísel na jednotky pro lidi.
var famUnit = map[string]string{"road": "km", "surfcar": "km", "surfservice": "km", "surftrack": "km", "surfpath": "km", "surfbike": "km", "speed": "km", "lit": "km", "smooth": "km", "lanes": "km", "sidewalk": "km", "tracktype": "km", "bike": "km", "rail": "km", "water": "km", "power": "km", "bldarea": "km2", "land": "km2"}

func unitVal(f string, v int64) float64 {
	switch famUnit[f] {
	case "km":
		return round(float64(v)/1e4, 2)
	case "km2":
		return round(float64(v)/1e6, 3)
	}
	return float64(v)
}

type areaOut struct {
	ID    int64   `json:"id"`
	Name  string  `json:"name"`
	Level int     `json:"level"`
	Kind  string  `json:"kind"`
	Pop   int64   `json:"population,omitempty"`
	KM2   float64 `json:"area_km2,omitempty"`
	In    string  `json:"in,omitempty"`
}

var levelKind = map[int]string{0: "stát", 4: "kraj", 5: "okres", 8: "obec", 9: "městská část", 10: "část obce"}

func (sv *Server) st() (*Stats, error) {
	if st := sv.s.stats.Load(); st != nil {
		return st, nil
	}
	return nil, apiErr{code: 503, msg: "statistiky se ještě počítají, zkus to za minutu"}
}
func (st *Stats) areaOut(s *Store, i uint32) areaOut {
	a := st.list[i]
	if a == nil {
		o := areaOut{Name: "Česko", Kind: "stát"}
		for _, x := range st.list[1:] {
			if x.Level == 4 {
				o.Pop, o.KM2 = o.Pop+x.Pop, o.KM2+x.KM2
			}
		}
		o.KM2 = round(o.KM2, 0)
		return o
	}
	o := areaOut{a.ID, a.Name, a.Level, levelKind[a.Level], a.Pop, round(a.KM2, 2), ""}
	if up := st.up(s, i); len(up) > 0 {
		o.In = st.list[up[len(up)-1]].Name
	}
	return o
}

// up vrátí nadřazená území od kraje dolů.
func (st *Stats) up(s *Store, i uint32) (out []uint32) {
	a := st.list[i]
	if a == nil {
		return
	}
	at := s.adm.at(st.inside(a))
	for _, l := range []int{4, 5, 8, 9} {
		if l < a.Level && at[l] != nil {
			if j := st.area[at[l].ID]; j != 0 {
				out = append(out, j)
			}
		}
	}
	return
}

var insideMemo sync.Map

// inside najde bod, který v území opravdu leží (střed obdélníku může být u protáhlé obce mimo).
func (st *Stats) inside(a *Admin) Pt {
	if v, ok := insideMemo.Load(a.P); ok {
		return v.(Pt)
	}
	b, p := a.P.Box, a.P.Box.center()
search:
	for n := 2; n < 64; n *= 2 {
		for y := 1; y < n; y++ {
			for x := 1; x < n; x++ {
				q := Pt{b.S + int32(int64(b.N-b.S)*int64(y)/int64(n)), b.W + int32(int64(b.E-b.W)*int64(x)/int64(n))}
				if a.P.has(q) {
					p = q
					break search
				}
			}
		}
	}
	insideMemo.Store(a.P, p)
	return p
}
func (st *Stats) findArea(p Params, k string) (uint32, error) {
	v := strings.TrimSpace(p.Get(k))
	if v == "" || v == "0" || norm(v) == "cesko" {
		return 0, nil
	}
	if id, err := strconv.ParseInt(v, 10, 64); err == nil {
		if i, ok := st.area[id]; ok {
			return i, nil
		}
		return 0, apiErr{code: 404, msg: "území s tímto číslem neznám"}
	}
	n, best := norm(v), uint32(0)
	score := func(a *Admin) float64 { // stejně pojmenovaných obcí je víc, přednost má větší
		return float64(a.Pop) + map[int]float64{8: 3, 4: 2, 5: 1}[a.Level]
	}
	for i, a := range st.list[1:] {
		if norm(a.Name) == n && (best == 0 || score(a) > score(st.list[best])) {
			best = uint32(i + 1)
		}
	}
	if best == 0 {
		return 0, apiErr{code: 404, msg: "území „" + v + "“ neznám"}
	}
	return best, nil
}

// stats: všechny rodiny ukazatelů jednoho území.
func (sv *Server) statsArea(p Params, r *http.Request) (any, error) {
	st, err := sv.st()
	if err != nil {
		return nil, err
	}
	i, err := st.findArea(p, "area")
	if err != nil {
		return nil, err
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	fam := map[string]map[string]float64{}
	for m, n := range st.names {
		if v := st.v[uint64(i)<<12|uint64(m)]; v != 0 {
			f, k, _ := strings.Cut(n, ":")
			if fam[f] == nil {
				fam[f] = map[string]float64{}
			}
			fam[f][k] = unitVal(f, v)
		}
	}
	parents := []areaOut{}
	if i != 0 {
		parents = append(parents, st.areaOut(sv.s, 0))
	}
	for _, j := range st.up(sv.s, i) {
		parents = append(parents, st.areaOut(sv.s, j))
	}
	return map[string]any{"area": st.areaOut(sv.s, i), "parents": parents, "stats": fam, "units": famUnit, "data_time": iso(sv.s.time), "sequence": st.seq, "checked": map[string]any{"at": iso(st.built), "differences": st.drift}, "attribution": attribution}, nil
}
func (sv *Server) statsAreas(p Params, r *http.Request) (any, error) {
	st, err := sv.st()
	if err != nil {
		return nil, err
	}
	q, lim := norm(p.Get("q")), 12
	type hit struct {
		i uint32
		s float64
	}
	var l []hit
	for i, a := range st.list {
		if a == nil {
			continue
		}
		n := norm(a.Name)
		if j := strings.Index(" "+n, " "+q); j >= 0 {
			s := math.Log10(float64(a.Pop)+10) + float64(10-a.Level)/10
			if n == q {
				s += 10
			} else if j == 0 {
				s += 3
			}
			l = append(l, hit{uint32(i), s})
		}
	}
	sort.Slice(l, func(i, j int) bool { return l[i].s > l[j].s })
	out := []areaOut{}
	for _, h := range l[:min(len(l), lim)] {
		out = append(out, st.areaOut(sv.s, h.i))
	}
	return map[string]any{"areas": out}, nil
}

// sel vybere ukazatele: „surfcar:asphalt|concrete“ a základ „surfcar“ (celá rodina) pro podíl.
func (st *Stats) sel(m string) (num, den []uint16, fam string, err error) {
	fam, vals, ok := strings.Cut(m, ":")
	want := map[string]bool{}
	for _, v := range strings.Split(vals, "|") {
		want[v] = true
	}
	for i, n := range st.names {
		f, v, _ := strings.Cut(n, ":")
		if f == fam {
			den = append(den, uint16(i))
			if !ok || want[v] {
				num = append(num, uint16(i))
			}
		}
	}
	if len(num) == 0 {
		err = bad("ukazatel „%s“ neznám", m)
	}
	return
}
func (st *Stats) sum(i uint32, ms []uint16) (v int64) {
	for _, m := range ms {
		v += st.v[uint64(i)<<12|uint64(m)]
	}
	return
}
func (sv *Server) statsRank(p Params, r *http.Request) (any, error) {
	st, err := sv.st()
	if err != nil {
		return nil, err
	}
	lvl, err := p.num("level", 4, 4, 10)
	if err != nil {
		return nil, err
	}
	lim, err := p.num("limit", 50, 1, 7000)
	if err != nil {
		return nil, err
	}
	in, err := st.findArea(p, "in")
	if err != nil {
		return nil, err
	}
	per := p.Get("per")
	if !slices.Contains([]string{"", "total", "share", "km2", "capita"}, per) {
		return nil, bad("per je total, share, km2 nebo capita")
	}
	least, err := p.num("min", 0, 0, 1e12)
	if err != nil {
		return nil, err
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	num, den, fam, err := st.sel(p.Get("metric"))
	if err != nil {
		return nil, err
	}
	if fam == "quality" { // základem je počet podniků, ne součet vlastností
		den = []uint16{st.ids["quality:all"]}
	}
	type row struct {
		areaOut
		Value float64 `json:"value"`
		Total float64 `json:"total"`
		Base  float64 `json:"base"`
	}
	out := []row{}
	for i, a := range st.list {
		if a == nil || a.Level != int(lvl) {
			continue
		}
		if a.Level == 4 && int64(st.area[a.ID]) != int64(i) {
			continue
		}
		if in != 0 && !slices.Contains(st.up(sv.s, uint32(i)), in) {
			continue
		}
		n, d := unitVal(fam, st.sum(uint32(i), num)), unitVal(fam, st.sum(uint32(i), den))
		if d == 0 || d < least {
			continue
		}
		v := n
		switch per {
		case "share":
			v = n / d * 100
		case "km2":
			if a.KM2 == 0 {
				continue
			}
			v = n / a.KM2
		case "capita":
			if a.Pop == 0 {
				continue
			}
			v = n / float64(a.Pop) * 1000
		}
		out = append(out, row{areaOut{ID: a.ID, Name: a.Name, Level: a.Level, Pop: a.Pop, KM2: round(a.KM2, 2)}, round(v, 3), n, d})
	}
	asc := p.Get("order") == "asc"
	sort.SliceStable(out, func(i, j int) bool {
		if asc {
			return out[i].Value < out[j].Value
		}
		return out[i].Value > out[j].Value
	})
	total := len(out)
	out = out[:min(len(out), int(lim))]
	for i := range out {
		if j := st.area[out[i].ID]; out[i].Level > 4 {
			if up := st.up(sv.s, j); len(up) > 0 {
				out[i].In = st.list[up[len(up)-1]].Name
			}
		}
	}
	return map[string]any{"metric": p.Get("metric"), "unit": famUnit[fam], "per": per, "count": total, "rows": out, "data_time": iso(sv.s.time), "attribution": attribution}, nil
}
func (sv *Server) statsShapes(p Params, r *http.Request) (any, error) {
	st, err := sv.st()
	if err != nil {
		return nil, err
	}
	lvl, err := p.num("level", 4, 4, 10)
	if err != nil {
		return nil, err
	}
	in, err := st.findArea(p, "in")
	if err != nil {
		return nil, err
	}
	if lvl > 5 && in == 0 && lvl != 8 {
		return nil, bad("pro části obcí zvol území parametrem in")
	}
	tol := 350.0
	if in != 0 {
		tol = 60
	}
	b, n := []byte(`{"type":"FeatureCollection","features":[`), 0
	for i, a := range st.list {
		if a == nil || a.Level != int(lvl) || in != 0 && !slices.Contains(st.up(sv.s, uint32(i)), in) {
			continue
		}
		if a.Level == 8 && !func() bool { x := sv.s.adm.at(st.inside(a))[4]; return x != nil && x.CZ }() {
			continue
		}
		if n++; n > 1 {
			b = append(b, ',')
		}
		b = append(b, `{"type":"Feature","id":`+itoa(a.ID)+`,"properties":{"name":`...)
		b = append(jstr(b, a.Name), `},"geometry":{"type":"MultiPolygon","coordinates":[`...)
		k := 0
		for _, g := range sv.s.shape(a, tol) {
			if len(g) < 4 || g[0] != g[len(g)-1] {
				continue
			}
			if k++; k > 1 {
				b = append(b, ',')
			}
			b = append(b, '[')
			b = append(jline(b, g), ']')
		}
		b = append(b, "]}}"...)
	}
	return rawBody{"application/geo+json; charset=utf-8", append(b, "]}"...)}, nil
}
func (sv *Server) statsTrend(p Params, r *http.Request) (any, error) {
	st, err := sv.st()
	if err != nil {
		return nil, err
	}
	type pt struct {
		Day   string  `json:"day"`
		Value float64 `json:"value"`
		Total float64 `json:"total,omitempty"`
	}
	out := []pt{}
	m, key := p.Get("metric"), p.Get("key")
	sv.s.trendMu.RLock()
	defer sv.s.trendMu.RUnlock()
	st.mu.RLock()
	defer st.mu.RUnlock()
	now := time.Now().In(zonePrague).Format("2006-01-02")
	if key != "" {
		for _, t := range sv.s.trend {
			if n, ok := t.Keys[key]; ok && t.Day != now {
				out = append(out, pt{Day: t.Day, Value: float64(n)})
			}
		}
		if k := st.keys[key]; k != nil {
			out = append(out, pt{Day: now, Value: float64(k.N[0] + k.N[1] + k.N[2])})
		}
		return map[string]any{"key": key, "days": out}, nil
	}
	num, den, fam, err := st.sel(m)
	if err != nil {
		return nil, err
	}
	for _, t := range sv.s.trend {
		var a, b int64
		for _, i := range num {
			a += t.Metrics[st.names[i]]
		}
		for _, i := range den {
			b += t.Metrics[st.names[i]]
		}
		if t.Day != now {
			out = append(out, pt{t.Day, unitVal(fam, a), unitVal(fam, b)})
		}
	}
	out = append(out, pt{now, unitVal(fam, st.sum(0, num)), unitVal(fam, st.sum(0, den))})
	return map[string]any{"metric": m, "unit": famUnit[fam], "days": out}, nil
}
func (sv *Server) contributors(p Params, r *http.Request) (any, error) {
	days, err := p.num("days", 7, 1, 366)
	if err != nil {
		return nil, err
	}
	lim, err := p.num("limit", 50, 1, 500)
	if err != nil {
		return nil, err
	}
	from := time.Now().In(zonePrague).AddDate(0, 0, 1-int(days)).Format("2006-01-02")
	type row struct {
		Name    string `json:"name"`
		Created int32  `json:"created"`
		Mod     int32  `json:"modified"`
		Deleted int32  `json:"deleted"`
		Total   int32  `json:"total"`
		Days    int    `json:"days"`
	}
	type day struct {
		Day     string `json:"day"`
		People  int    `json:"people"`
		Changes int32  `json:"changes"`
	}
	m, ds := map[string]*row{}, []day{}
	c := sv.s.contrib
	c.mu.RLock()
	first := ""
	for d, us := range c.days {
		if first == "" || d < first {
			first = d
		}
		if d < from {
			continue
		}
		x := day{Day: d}
		for u, n := range us {
			r := m[u]
			if r == nil {
				r = &row{Name: u}
				m[u] = r
			}
			r.Created, r.Mod, r.Deleted, r.Total, r.Days = r.Created+n[0], r.Mod+n[1], r.Deleted+n[2], r.Total+n[0]+n[1]+n[2], r.Days+1
			x.People, x.Changes = x.People+1, x.Changes+n[0]+n[1]+n[2]
		}
		ds = append(ds, x)
	}
	c.mu.RUnlock()
	l := make([]*row, 0, len(m))
	for _, r := range m {
		l = append(l, r)
	}
	sort.Slice(l, func(i, j int) bool {
		return l[i].Total > l[j].Total || l[i].Total == l[j].Total && l[i].Name < l[j].Name
	})
	sort.Slice(ds, func(i, j int) bool { return ds[i].Day < ds[j].Day })
	return map[string]any{"people": len(l), "contributors": l[:min(len(l), int(lim))], "days": ds, "available_from": first, "attribution": attribution}, nil
}

// ---- Taginfo
type keyOut struct {
	Key    string `json:"key"`
	All    int32  `json:"count"`
	Nodes  int32  `json:"nodes"`
	Ways   int32  `json:"ways"`
	Rels   int32  `json:"relations"`
	Values int    `json:"values,omitempty"`
}

func (st *Stats) keyList(q string) []keyOut {
	cnt := map[string]int{}
	for k := range st.pairs {
		cnt[k[0]]++
	}
	out := make([]keyOut, 0, len(st.keys))
	for k, v := range st.keys {
		if n := v.N[0] + v.N[1] + v.N[2]; n > 0 && (q == "" || strings.Contains(strings.ToLower(k), q)) {
			out = append(out, keyOut{k, n, v.N[0], v.N[1], v.N[2], cnt[k] + v.rare()})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].All > out[j].All || out[i].All == out[j].All && out[i].Key < out[j].Key
	})
	return out
}
func (sv *Server) tagKeys(p Params, r *http.Request) (any, error) {
	st, err := sv.st()
	if err != nil {
		return nil, err
	}
	lim, e1 := p.num("limit", 50, 1, 1000)
	off, e2 := p.num("offset", 0, 0, 1e6)
	if e1 != nil || e2 != nil {
		return nil, bad("neplatný limit nebo offset")
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	l := st.keyList(strings.ToLower(p.Get("q")))
	return map[string]any{"total": len(l), "keys": l[min(len(l), int(off)):min(len(l), int(off+lim))], "data_time": iso(sv.s.time), "attribution": attribution}, nil
}

type valOut struct {
	Value string `json:"value"`
	All   int32  `json:"count"`
	Nodes int32  `json:"nodes"`
	Ways  int32  `json:"ways"`
	Rels  int32  `json:"relations"`
}

func (st *Stats) values(key, q string) (out []valOut) {
	for k, n := range st.pairs {
		if k[0] == key && (q == "" || strings.Contains(strings.ToLower(k[1]), q)) {
			out = append(out, valOut{k[1], n[0] + n[1] + n[2], n[0], n[1], n[2]})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].All > out[j].All || out[i].All == out[j].All && out[i].Value < out[j].Value
	})
	return
}

// tagInfo: podrobnosti o klíči nebo tagu. Velké soubory se prochází rovnoměrným vzorkem a výsledek je označený jako odhad.
func (sv *Server) tagInfo(p Params, r *http.Request) (any, error) {
	st, err := sv.st()
	if err != nil {
		return nil, err
	}
	key, val := p.Get("key"), p.Get("value")
	if key == "" {
		return nil, bad("chybí key")
	}
	lim, err := p.num("limit", 40, 1, 500)
	if err != nil {
		return nil, err
	}
	s := sv.s
	st.mu.RLock()
	ks := st.keys[key]
	if ks == nil || ks.N == [3]int32{} {
		st.mu.RUnlock()
		return nil, apiErr{code: 404, msg: "klíč „" + key + "“ se v Česku nepoužívá"}
	}
	out := map[string]any{"key": key, "attribution": attribution, "data_time": iso(s.time)}
	n := ks.N
	if val == "" {
		vs := st.values(key, strings.ToLower(p.Get("q")))
		out["values_total"] = len(vs) + ks.rare()
		sum := int32(0)
		for _, v := range vs {
			sum += v.All
		}
		out["values"], out["rare_objects"] = vs[:min(len(vs), int(lim))], max(0, n[0]+n[1]+n[2]-sum)
	} else {
		out["value"] = val
		n = st.pairs[[2]string{key, val}]
	}
	st.mu.RUnlock()
	tm := term("k", key)
	if val != "" {
		tm = term("k", key, val)
	}
	const want = 40000
	total := s.seg.terms.est(tm, tm|ordMask)
	step := max(1, (total+want-1)/want)
	if n == [3]int32{} && total == 0 {
		return nil, apiErr{code: 404, msg: "tag „" + key + "=" + val + "“ se v Česku nepoužívá"}
	}
	f := &Filter{K: key}
	if val != "" {
		f.Op, f.V = "=", val
	}
	combos, kraje, grid := map[string]int{}, map[string]int{}, map[[2]int32]int{}
	km, m2, seen := 0.0, 0.0, 0
	var ages [24]int
	rd, i := s.seg.reader(), 0
	cur := s.seg.terms.cursor()
	dl := time.Now().Add(6 * time.Second)
	for ok := cur.seek(tm); ok && cur.cur&^ordMask == tm; ok = cur.next() {
		if i++; i%step != 0 && step > 1 {
			continue
		}
		ord := int(cur.cur & ordMask)
		if s.dead[ord/64]>>(ord%64)&1 == 1 {
			continue
		}
		o := decode(rd.at(ord), s.seg.dict)
		if !f.matchTags2(o) {
			continue
		}
		if seen++; seen&255 == 0 && time.Now().After(dl) {
			return nil, errTimeout
		}
		for _, t := range o.Tags {
			if t.K != key {
				combos[t.K]++
			}
		}
		c := o.Box.center()
		if a := s.adm.at(c)[4]; a != nil && a.CZ {
			kraje[a.Name]++
		}
		grid[[2]int32{floorDiv(c.Lat, 250000), floorDiv(c.Lon, 400000)}]++
		if o.T == WAY {
			if isPolygon(o) {
				m2 += math.Abs(ringArea(o.Pts)) * mPerUnit * mPerUnit * cosLat(c.Lat)
			} else {
				km += lineLen(o.Pts) / 1000
			}
		}
		if y := time.Unix(o.TS, 0).UTC().Year() - 2005; y >= 0 && y < len(ages) {
			ages[y]++
		}
	}
	for _, o := range s.dterm[tm] {
		if !o.dead && f.matchTags2(o) && (step == 1 || seen == 0) {
			seen++
			if o.T == WAY && !isPolygon(o) {
				km += lineLen(o.Pts) / 1000
			}
		}
	}
	if val != "" && n == [3]int32{} { // vzácná hodnota se průběžně nepočítá
		n[0] = int32(seen)
	}
	k := float64(step)
	type kv struct {
		Name  string  `json:"name"`
		Share float64 `json:"share"`
		Index float64 `json:"index,omitempty"`
	}
	list := func(m map[string]int, top int) []kv {
		l := []kv{}
		for a, b := range m {
			l = append(l, kv{Name: a, Share: round(100*float64(b)/float64(max(seen, 1)), 1)})
		}
		sort.Slice(l, func(i, j int) bool {
			return l[i].Share > l[j].Share || l[i].Share == l[j].Share && l[i].Name < l[j].Name
		})
		return l[:min(top, len(l))]
	}
	g := [][3]float64{}
	for c, b := range grid {
		g = append(g, [3]float64{float64(c[0])*.025 + .0125, float64(c[1])*.04 + .02, math.Round(float64(b) * k)})
	}
	sort.Slice(g, func(i, j int) bool {
		return g[i][2] > g[j][2] || g[i][2] == g[j][2] && (g[i][0] < g[j][0] || g[i][0] == g[j][0] && g[i][1] < g[j][1])
	})
	yr := map[string]int{}
	for y, b := range ages {
		if b > 0 {
			yr[strconv.Itoa(2005+y)] = int(math.Round(float64(b) * k))
		}
	}
	out["count"], out["nodes"], out["ways"], out["relations"] = n[0]+n[1]+n[2], n[0], n[1], n[2]
	out["estimate"], out["sample"] = step > 1, seen
	out["km"], out["area_km2"] = round(km*k, 1), round(m2*k/1e6, 2)
	out["combinations"], out["regions"], out["grid"], out["last_edit_year"] = list(combos, 25), list(kraje, 14), g, yr
	return out, nil
}
func (f *Filter) matchTags2(o *Obj) bool { // otisk může kolidovat, proto se ověřuje
	for _, t := range o.Tags {
		if t.K == f.K {
			return f.Op == "" || t.V == f.V
		}
	}
	return false
}

type memo struct {
	mu sync.Mutex
	m  map[string]memoItem
}
type memoItem struct {
	v any
	t time.Time
}

func (m *memo) get(k string, ttl time.Duration, fn func() (any, error)) (any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if x, ok := m.m[k]; ok && time.Since(x.t) < ttl {
		return x.v, nil
	}
	v, err := fn()
	if err == nil {
		if m.m == nil {
			m.m = map[string]memoItem{}
		}
		m.m[k] = memoItem{v, time.Now()}
	}
	return v, err
}

// tagRising: co v posledních dnech skutečně přibylo a ubylo, přímo ze záznamu změn.
func (sv *Server) tagRising(p Params, r *http.Request) (any, error) {
	h, err := p.num("hours", 24, 1, 168)
	if err != nil {
		return nil, err
	}
	return sv.memo.get(fmt.Sprint("rising", h), 10*time.Minute, func() (any, error) {
		s, plus, minus := sv.s, map[string]int{}, map[string]int{}
		dl := time.Now().Add(15 * time.Second)
		n := 0
		var e2 error
		s.hist.each(s.hist.after(s.time-int64(h*3600)), func(e HEntry) bool {
			if e.Act == 255 || e.Act == 4 {
				return true
			}
			if n++; n&511 == 0 && time.Now().After(dl) {
				e2 = errTimeout
				return false
			}
			a, b, err := s.hist.load(e)
			if err != nil {
				e2 = err
				return false
			}
			has := func(o *Obj, t Tag) bool { return o != nil && o.Get(t.K) == t.V }
			cnt := func(m map[string]int, x, y *Obj) {
				if x != nil {
					for _, t := range x.Tags {
						if !has(y, t) {
							k := t.K
							if enumKeys[t.K] {
								k += "=" + t.V
							}
							m[k]++
						}
					}
				}
			}
			cnt(plus, b, a)
			cnt(minus, a, b)
			return true
		})
		if e2 != nil {
			return nil, e2
		}
		type row struct {
			Tag   string `json:"tag"`
			Plus  int    `json:"added"`
			Minus int    `json:"removed"`
			Net   int    `json:"net"`
		}
		var l []row
		for k, v := range plus {
			l = append(l, row{k, v, minus[k], v - minus[k]})
		}
		for k, v := range minus {
			if plus[k] == 0 {
				l = append(l, row{k, 0, v, -v})
			}
		}
		sort.Slice(l, func(i, j int) bool { return l[i].Net > l[j].Net || l[i].Net == l[j].Net && l[i].Tag < l[j].Tag })
		up := l[:min(40, len(l))]
		down := slices.Clone(l[max(0, len(l)-20):])
		slices.Reverse(down)
		up = slices.DeleteFunc(slices.Clone(up), func(x row) bool { return x.Net <= 0 })
		down = slices.DeleteFunc(down, func(x row) bool { return x.Net >= 0 })
		return map[string]any{"hours": h, "changes": n, "rising": append([]row{}, up...), "falling": append([]row{}, down...), "from": iso(max(s.time-int64(h*3600), s.seg0()))}, nil
	})
}

// Jazykové přípony (name:be, name:de) se liší právem.
var reLang = regexp.MustCompile(`:[a-z]{2,3}([-_][A-Za-z]+)?$`)

// Platné zápisy, které se jen náhodou podobají běžnějším.
var validRare = map[string]bool{"services": true, "tower": true, "stairs": true, "houses": true, "garage": true, "shops": true}

type typoRow struct {
	Key    string `json:"key"`
	Value  string `json:"value,omitempty"`
	Count  int32  `json:"count"`
	Better string `json:"suggestion"`
	Common int32  `json:"suggestion_count"`
}

func (sv *Server) tagTypos(p Params, r *http.Request) (any, error) {
	st, err := sv.st()
	if err != nil {
		return nil, err
	}
	return sv.memo.get("typos", 30*time.Minute, func() (any, error) {
		type row = typoRow
		type ent struct {
			s string
			n int32
			m uint32
		}
		find := func(all []ent) (out [][2]ent) {
			var big []ent
			for _, e := range all {
				if e.n >= 200 && len(e.s) > 4 {
					big = append(big, e)
				}
			}
			for _, e := range all {
				if validRare[e.s] || reLang.MatchString(e.s) || e.n > 15 || len(e.s) < 5 || strings.ContainsAny(e.s, "0123456789;") {
					continue
				}
				for _, b := range big {
					if d := len(b.s) - len(e.s); d > 1 || d < -1 || b.n < e.n*50 {
						continue
					}
					if norm(e.s) == norm(b.s) && e.s != b.s || editDist(strings.ToLower(e.s), strings.ToLower(b.s), 1) == 1 {
						out = append(out, [2]ent{e, b})
						break
					}
				}
			}
			return
		}
		st.mu.RLock()
		defer st.mu.RUnlock()
		var ks []ent
		for k, v := range st.keys {
			if n := v.N[0] + v.N[1] + v.N[2]; n > 0 {
				ks = append(ks, ent{s: k, n: n})
			}
		}
		out := []row{}
		for _, x := range find(ks) {
			out = append(out, row{Key: x[0].s, Count: x[0].n, Better: x[1].s, Common: x[1].n})
		}
		by := map[string][]ent{}
		for k, n := range st.pairs {
			if enumKeys[k[0]] {
				by[k[0]] = append(by[k[0]], ent{s: k[1], n: n[0] + n[1] + n[2]})
			}
		}
		for k, l := range by {
			for _, x := range find(l) {
				out = append(out, row{k, x[0].s, x[0].n, x[1].s, x[1].n})
			}
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].Common > out[j].Common || out[i].Common == out[j].Common && out[i].Key+out[i].Value < out[j].Key+out[j].Value
		})
		return map[string]any{"total": len(out), "typos": out[:min(300, len(out))]}, nil
	})
}

// ---- Odpovědi ve tvaru taginfo (verze 4), jen nejpoužívanější adresy
func (sv *Server) taginfo4(p Params, r *http.Request) (any, error) {
	st, err := sv.st()
	if err != nil {
		return nil, err
	}
	rp, e1 := p.num("rp", 100, 1, 999)
	pg, e2 := p.num("page", 1, 1, 1e6)
	if e1 != nil || e2 != nil {
		return nil, bad("neplatné rp nebo page")
	}
	q := strings.ToLower(p.Get("query"))
	tot := 0.0
	for _, x := range sv.s.seg.Meta.Tagged {
		tot += float64(x)
	}
	data := []any{}
	total := 0
	cut := func(n int) (int, int) { return min(n, int(rp*(pg-1))), min(n, int(rp*pg)) }
	st.mu.RLock()
	defer st.mu.RUnlock()
	switch r.URL.Path {
	case "/api/4/keys/all":
		l := st.keyList(q)
		total = len(l)
		a, b := cut(total)
		for _, k := range l[a:b] {
			data = append(data, map[string]any{"key": k.Key, "count_all": k.All, "count_all_fraction": round(float64(k.All)/tot, 4), "count_nodes": k.Nodes, "count_ways": k.Ways, "count_relations": k.Rels, "values_all": k.Values})
		}
	case "/api/4/key/values":
		l, ks := st.values(p.Get("key"), q), st.keys[p.Get("key")]
		total = len(l)
		a, b := cut(total)
		for _, v := range l[a:b] {
			data = append(data, map[string]any{"value": v.Value, "count": v.All, "fraction": round(float64(v.All)/float64(ks.N[0]+ks.N[1]+ks.N[2]), 4)})
		}
	case "/api/4/key/stats", "/api/4/tag/stats":
		n := st.pairs[[2]string{p.Get("key"), p.Get("value")}]
		if strings.HasSuffix(r.URL.Path, "key/stats") {
			n = [3]int32{}
			if k := st.keys[p.Get("key")]; k != nil {
				n = k.N
			}
		}
		for i, t := range []string{"all", "nodes", "ways", "relations"} {
			c := n[0] + n[1] + n[2]
			if i > 0 {
				c = n[i-1]
			}
			data = append(data, map[string]any{"type": t, "count": c})
		}
		total = 4
	default:
		return nil, apiErr{code: 404, msg: "z API taginfo umím keys/all, key/values, key/stats a tag/stats"}
	}
	return map[string]any{"url": r.URL.RequestURI(), "data_until": iso(sv.s.time), "page": pg, "rp": rp, "total": total, "data": data}, nil
}
func (sv *Server) ovStatus(p Params, r *http.Request) (any, error) {
	n := time.Now().UTC().Format(time.RFC3339)
	return rawBody{"text/plain; charset=utf-8", []byte("Connected as: 0\nCurrent time: " + n + "\nAnnounced endpoint: none\nRate limit: 0\nCurrently running queries (pid, space limit, time limit, start time):\n")}, nil
}
