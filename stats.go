package main

import (
	"bufio"
	"encoding/json"
	"hash/fnv"
	"log"
	"maps"
	"math"
	"math/bits"

	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// Statistiky se neplánují, ale udržují: každá změna zná starou i novou podobu objektu,
// takže se starý příspěvek odečte a nový přičte. Jednou denně se vše pro kontrolu spočítá znovu.
// Klíč hodnoty je (území << 12 | ukazatel), území 0 je celé Česko. Vše v celých číslech, aby se nesčítaly chyby:
// délky v decimetrech, plochy v metrech čtverečních.
type Stats struct {
	mu    sync.RWMutex
	v     map[uint64]int64
	ids   map[string]uint16
	names []string
	area  map[int64]uint32
	list  []*Admin // list[i] = území s číslem i, [0] = nil
	rel   map[int64]relPart
	keys  map[string]*KeyStat
	pairs map[[2]string][3]int32
	allow map[[2]string]bool
	count func(k, v string) int
	dict  map[string]uint32
	built int64
	took  time.Duration
	drift int
	seq   int64
}
type relPart struct {
	at    [6]uint32
	parts []part
}
type part struct {
	m string
	v int64
}
type KeyStat struct {
	N   [3]int32
	hll *[256]uint8 // odhad počtu různých vzácných hodnot
}

// Hodnoty těchto klíčů se počítají všechny, i vzácné, kvůli hledání překlepů.
var enumKeys = map[string]bool{"highway": true, "surface": true, "amenity": true, "shop": true, "landuse": true, "natural": true, "leisure": true, "tourism": true, "building": true, "barrier": true, "cuisine": true, "sport": true, "railway": true, "waterway": true, "power": true, "man_made": true, "historic": true, "office": true, "craft": true, "access": true, "bicycle": true, "foot": true, "smoothness": true, "tracktype": true}

func newStats(s *Store) *Stats {
	st := &Stats{v: map[uint64]int64{}, ids: map[string]uint16{}, area: map[int64]uint32{}, list: []*Admin{nil}, rel: map[int64]relPart{}, keys: map[string]*KeyStat{}, pairs: map[[2]string][3]int32{}, allow: map[[2]string]bool{}, dict: s.seg.dict.vm}
	for _, a := range s.adm.list {
		if a.Level == 4 && !a.CZ || a.Level == 6 || a.Level == 7 || a.Level < 4 {
			continue
		}
		st.area[a.ID] = uint32(len(st.list))
		st.list = append(st.list, a)
	}
	// Segment se slučováním vyměňuje, proto se čte vždy ten aktuální.
	st.count = func(k, v string) int { t := term("k", k, v); return s.seg.terms.est(t, t|ordMask) }
	return st
}
func (st *Stats) fork() *Stats {
	return &Stats{v: map[uint64]int64{}, ids: map[string]uint16{}, area: st.area, list: st.list, rel: map[int64]relPart{}, keys: map[string]*KeyStat{}, pairs: map[[2]string][3]int32{}, allow: maps.Clone(st.allow), dict: st.dict, count: st.count}
}

// at vrátí čísla území od republiky po část obce. Mimo české kraje vrací false.
func (st *Stats) at(adm *Admins, p Pt) (out [6]uint32, ok bool) {
	a := adm.at(p)
	if a[4] == nil || !a[4].CZ {
		return
	}
	for i, l := range [5]int{4, 5, 8, 9, 10} {
		if a[l] != nil {
			out[i+1] = st.area[a[l].ID]
		}
	}
	return out, true
}

// val nechá jen hodnoty, které se v datech opakují. Ostatní spadnou do „*“, chybějící do „?“.
func (st *Stats) val(k, v string) string {
	if v == "" {
		return "?"
	}
	key := [2]string{k, v}
	ok, hit := st.allow[key]
	if !hit {
		ok = len(v) < 40 && st.count(k, v) >= 25
		st.allow[[2]string{k, strings.Clone(v)}] = ok
	}
	if !ok {
		return "*"
	}
	return v
}

var carRoads = map[string]bool{"motorway": true, "motorway_link": true, "trunk": true, "trunk_link": true, "primary": true, "primary_link": true, "secondary": true, "secondary_link": true, "tertiary": true, "tertiary_link": true, "unclassified": true, "residential": true, "living_street": true, "road": true}
var pathRoads = map[string]bool{"path": true, "footway": true, "cycleway": true, "bridleway": true, "steps": true, "pedestrian": true}
var landVals = map[string]bool{"forest": true, "farmland": true, "meadow": true, "grass": true, "residential": true, "industrial": true, "commercial": true, "retail": true, "orchard": true, "vineyard": true, "farmyard": true, "quarry": true, "cemetery": true, "allotments": true, "railway": true, "military": true, "construction": true, "brownfield": true, "greenfield": true, "landfill": true, "recreation_ground": true, "plant_nursery": true, "garages": true, "basin": true, "religious": true, "education": true}
var naturalVals = map[string]bool{"wood": true, "water": true, "scrub": true, "grassland": true, "wetland": true, "heath": true, "bare_rock": true, "scree": true, "sand": true, "beach": true}
var business = map[string]bool{"cafe": true, "restaurant": true, "pub": true, "bar": true, "fast_food": true, "pharmacy": true, "bank": true, "post_office": true, "doctors": true, "dentist": true, "library": true, "fuel": true, "ice_cream": true, "veterinary": true, "cinema": true, "clinic": true}

func first(o *Obj, ks ...string) string {
	for _, k := range ks {
		if v := o.Get(k); v != "" {
			return v
		}
	}
	return ""
}

// parts vyjmenuje příspěvky objektu. lines dodá geometrii relace.
func (st *Stats) parts(o *Obj, out []part, lines func(*Obj) [][]Pt) []part {
	if len(o.Tags) == 0 {
		return out
	}
	add := func(m string, v int64) {
		if v != 0 {
			out = append(out, part{m, v})
		}
	}
	add("obj:"+typeName[o.T], 1)
	if o.TS > tsBase {
		add("age:"+time.Unix(o.TS, 0).UTC().Format("2006"), 1)
	}
	area := func() int64 {
		a := 0.0
		if o.T == WAY {
			if !isArea(o) {
				return 0
			}
			a = math.Abs(ringArea(o.Pts))
		} else if o.T == REL && o.Get("type") == "multipolygon" {
			var outer [][]Pt
			for _, r := range rings(lines(o)) {
				if len(r) < 4 || r[0] != r[len(r)-1] {
					return 0 // neúplná plocha na okraji dat
				}
				outer = append(outer, r)
			}
			a = ringsArea(outer)
		}
		return int64(math.Round(math.Max(0, a) * mPerUnit * mPerUnit * cosLat(o.Box.center().Lat)))
	}
	h := o.Get("highway")
	if o.T == WAY && h != "" && o.Get("area") != "yes" && h != "proposed" && h != "construction" {
		d := int64(math.Round(lineLen(o.Pts) * 10))
		add("road:"+st.val("highway", h), d)
		sf := st.val("surface", o.Get("surface"))
		switch {
		case carRoads[h]:
			add("surfcar:"+sf, d)
			add("speed:"+st.val("maxspeed", o.Get("maxspeed")), d)
			add("lit:"+st.val("lit", o.Get("lit")), d)
			add("smooth:"+st.val("smoothness", o.Get("smoothness")), d)
			add("lanes:"+st.val("lanes", o.Get("lanes")), d)
			w := st.val("sidewalk", o.Get("sidewalk"))
			if w == "?" {
				w = st.val("sidewalk:both", first(o, "sidewalk:both", "sidewalk:left", "sidewalk:right"))
			}
			add("sidewalk:"+w, d)
			if cw := first(o, "cycleway", "cycleway:both", "cycleway:right", "cycleway:left"); cw == "lane" || cw == "track" || cw == "shared_lane" || cw == "share_busway" {
				add("bike:"+cw, d)
			}
		case h == "service":
			add("surfservice:"+sf, d)
		case h == "track":
			add("surftrack:"+sf, d)
			add("tracktype:"+st.val("tracktype", o.Get("tracktype")), d)
		case pathRoads[h]:
			add("surfpath:"+sf, d)
		}
		if b := o.Get("bicycle"); h == "cycleway" || b == "designated" && pathRoads[h] {
			k := "cycleway"
			if h != "cycleway" {
				k = "designated"
			}
			add("bike:"+k, d)
			add("surfbike:"+sf, d)
		}
	}
	if o.T == WAY {
		if v := o.Get("railway"); v != "" && !isArea(o) {
			add("rail:"+st.val("railway", v), int64(math.Round(lineLen(o.Pts)*10)))
		}
		if v := o.Get("waterway"); v == "river" || v == "stream" || v == "canal" || v == "ditch" || v == "drain" {
			add("water:"+v, int64(math.Round(lineLen(o.Pts)*10)))
		}
		if v := o.Get("power"); v == "line" || v == "minor_line" || v == "cable" {
			add("power:"+v, int64(math.Round(lineLen(o.Pts)*10)))
		}
	}
	if v := o.Get("building"); v != "" && v != "no" && o.T != NODE {
		add("bld:"+st.val("building", v), 1)
		add("bldarea:all", area())
		l := o.Get("building:levels")
		if l != "" {
			l = st.val("building:levels", l)
		} else {
			l = "?"
		}
		add("levels:"+l, 1)
	}
	if o.Get("addr:housenumber") != "" || o.Get("addr:conscriptionnumber") != "" {
		add("addr:all", 1)
	}
	poi := false
	for _, k := range [...]string{"amenity", "shop", "tourism", "leisure", "historic", "healthcare", "craft", "office"} {
		if v := o.Get(k); v != "" && v != "no" {
			add("poi:"+k+"="+st.val(k, v), 1)
			poi = poi || k == "shop" || k == "amenity" && business[v]
		}
	}
	if o.T == NODE {
		for _, x := range [...][2]string{{"natural", "tree"}, {"natural", "peak"}, {"natural", "spring"}, {"highway", "bus_stop"}, {"highway", "crossing"}, {"highway", "street_lamp"}, {"highway", "traffic_signals"}, {"emergency", "defibrillator"}, {"emergency", "fire_hydrant"}, {"railway", "station"}, {"railway", "tram_stop"}} {
			if o.Get(x[0]) == x[1] {
				add("poi:"+x[0]+"="+x[1], 1)
			}
		}
	}
	if poi {
		add("quality:all", 1)
		for m, ks := range map[string][]string{"name": {"name"}, "opening_hours": {"opening_hours"}, "contact": {"phone", "contact:phone", "website", "contact:website", "email", "contact:email"}, "wheelchair": {"wheelchair"}, "address": {"addr:housenumber", "addr:conscriptionnumber", "addr:street"}} {
			if first(o, ks...) != "" {
				add("quality:"+m, 1)
			}
		}
	}
	if o.T != NODE {
		if v := o.Get("landuse"); landVals[v] {
			add("land:"+v, area())
		} else if v := o.Get("natural"); naturalVals[v] {
			add("land:"+v, area())
		}
	}
	return out
}
func (st *Stats) metric(n string) uint16 {
	i, ok := st.ids[n]
	if !ok {
		if len(st.names) >= 4095 {
			return st.metric("other:*")
		}
		i = uint16(len(st.names))
		st.ids[n], st.names = i, append(st.names, n)
	}
	return i
}
func (st *Stats) put(at [6]uint32, ps []part, sign int64) {
	for _, p := range ps {
		m := uint64(st.metric(p.m))
		for i, a := range at {
			if i == 0 || a != 0 {
				k := uint64(a)<<12 | m
				if v := st.v[k] + sign*p.v; v == 0 {
					delete(st.v, k)
				} else {
					st.v[k] = v
				}
			}
		}
	}
}
func (st *Stats) tags(o *Obj, sign int32) {
	for _, t := range o.Tags {
		k := st.keys[t.K]
		if k == nil {
			k = &KeyStat{}
			st.keys[strings.Clone(t.K)] = k
		}
		k.N[o.T] += sign
		if _, ok := st.dict[t.V]; ok || enumKeys[t.K] {
			p := [2]string{t.K, t.V}
			n, old := st.pairs[p]
			if !old {
				p = [2]string{strings.Clone(t.K), strings.Clone(t.V)}
			}
			if n[o.T] += sign; n == [3]int32{} {
				delete(st.pairs, p)
			} else {
				st.pairs[p] = n
			}
		} else if sign > 0 {
			if k.hll == nil {
				k.hll = new([256]uint8)
			}
			h := fnv.New64a()
			h.Write([]byte(t.V))
			x := h.Sum64()
			x ^= x >> 33
			x *= 0xff51afd7ed558ccd
			x ^= x >> 33
			if r := uint8(bits.LeadingZeros64(x<<8|1)) + 1; r > k.hll[x>>56] {
				k.hll[x>>56] = r
			}
		}
	}
}
func (k *KeyStat) rare() int {
	if k.hll == nil {
		return 0
	}
	sum, zero := 0.0, 0.0
	for _, r := range k.hll {
		sum += math.Pow(2, -float64(r))
		if r == 0 {
			zero++
		}
	}
	e := 0.7182725932495458 * 256 * 256 / sum
	if e < 640 && zero > 0 {
		e = 256 * math.Log(256/zero)
	}
	return int(math.Round(e))
}

// one přičte nebo odečte jeden objekt. Plochy relací si pamatuje, protože jejich stará geometrie už neexistuje.
func (st *Stats) one(o *Obj, adm *Admins, sign int64, lines func(*Obj) [][]Pt, buf []part) []part {
	st.tags(o, int32(sign))
	if o.T == REL {
		if old, ok := st.rel[o.ID]; ok {
			st.put(old.at, old.parts, -1)
			delete(st.rel, o.ID)
		}
		if sign < 0 || o.Box.empty() {
			return buf
		}
		at, ok := st.at(adm, o.Box.center())
		if !ok {
			return buf
		}
		ps := st.parts(o, nil, lines)
		st.put(at, ps, 1)
		st.rel[o.ID] = relPart{at, ps}
		return buf
	}
	if len(o.Tags) == 0 || o.Box.empty() {
		return buf
	}
	if at, ok := st.at(adm, inner1(o)); ok {
		buf = st.parts(o, buf[:0], lines)
		st.put(at, buf, sign)
	}
	return buf
}
func (st *Stats) merge(b *Stats) {
	for k, v := range b.v {
		n := k&^4095 | uint64(st.metric(b.names[k&4095]))
		if st.v[n] += v; st.v[n] == 0 {
			delete(st.v, n)
		}
	}
	for k, v := range b.rel {
		st.rel[k] = v
	}
	for k, v := range b.keys {
		a := st.keys[k]
		if a == nil {
			st.keys[k] = v
			continue
		}
		for i := range a.N {
			a.N[i] += v.N[i]
		}
		if v.hll != nil {
			if a.hll == nil {
				a.hll = v.hll
			} else {
				for i := range a.hll {
					a.hll[i] = max(a.hll[i], v.hll[i])
				}
			}
		}
	}
	for k, v := range b.pairs {
		n := st.pairs[k]
		for i := range n {
			n[i] += v[i]
		}
		st.pairs[k] = n
	}
	for k, v := range b.allow {
		st.allow[k] = v
	}
}

// scanSegment projde neměnný segment. Běží bez zámku, jen brání výměně segmentu.
func (st *Stats) scanSegment(s *Store, seg *Segment, adm *Admins, workers int) {
	const chunk = 4096
	lines := func(o *Obj) (out [][]Pt) {
		for _, m := range o.Mem {
			if m.T == WAY && m.Role != "subarea" {
				if ord := seg.find(okey(WAY, m.ID)); ord >= 0 {
					out = append(out, seg.get(ord).Pts)
				} else {
					return nil
				}
			}
		}
		return
	}
	var wg sync.WaitGroup
	parts := make([]*Stats, workers)
	for w := range parts {
		p := st.fork()
		parts[w] = p
		wg.Add(1)
		go func() {
			defer wg.Done()
			rd, buf := seg.reader(), []part{}
			for a := w * chunk; a < seg.Meta.Objects; a += workers * chunk {
				for o := a; o < min(a+chunk, seg.Meta.Objects); o++ {
					buf = p.one(decode(rd.at(o), seg.dict), adm, 1, lines, buf)
				}
				if a/chunk%64 == 0 {
					runtime.Gosched()
				}
			}
		}()
	}
	wg.Wait()
	for i, p := range parts {
		st.merge(p)
		parts[i] = nil
	}
}

// apply zapracuje změny, které už jsou v živé vrstvě.
func (st *Stats) apply(s *Store, cs []Change) {
	st.mu.Lock()
	defer st.mu.Unlock()
	rels := map[int64]bool{}
	var buf []part
	for _, c := range cs {
		if c.Key>>62 == uint64(REL) {
			if c.Old != nil {
				st.tags(c.Old, -1)
			}
			if c.New != nil {
				st.tags(c.New, 1)
			}
			rels[int64(c.Key<<2>>28)] = true
			continue
		}
		if c.Old != nil {
			buf = st.one(c.Old, s.adm, -1, s.lines, buf)
		}
		if c.New != nil {
			buf = st.one(c.New, s.adm, 1, s.lines, buf)
		}
		if c.Key>>62 == uint64(WAY) { // změna tvaru cesty mění i plochu relace, do které patří
			s.parentRels(WAY, int64(c.Key<<2>>28), func(r *Obj) {
				if r.Get("type") == "multipolygon" {
					rels[r.ID] = true
				}
			})
		}
	}
	for id := range rels {
		if old, ok := st.rel[id]; ok {
			st.put(old.at, old.parts, -1)
			delete(st.rel, id)
		}
		if o := s.Get(REL, id); o != nil && !o.Box.empty() {
			if at, ok := st.at(s.adm, o.Box.center()); ok {
				ps := st.parts(o, nil, s.lines)
				st.put(at, ps, 1)
				st.rel[id] = relPart{at, ps}
			}
		}
	}
	st.seq = s.seq
}

// diff spočítá, v kolika hodnotách se liší průběžné a čerstvě spočítané statistiky.
func (st *Stats) diff(b *Stats) (n int) {
	flat := func(x *Stats) map[string]int64 {
		m := make(map[string]int64, len(x.v))
		for k, v := range x.v {
			id := int64(0)
			if a := x.list[k>>12]; a != nil {
				id = a.ID
			}
			m[x.names[k&4095]+"@"+itoa(id)] = v
		}
		return m
	}
	a, c := flat(st), flat(b)
	for k, v := range a {
		if c[k] != v {
			if n++; n <= 5 {
				log.Printf("statistika %s: průběžně %d, znovu %d", k, v, c[k])
			}
		}
	}
	for k := range c {
		if _, ok := a[k]; !ok {
			n++
		}
	}
	return
}

func (s *Store) buildStats(workers int) {
	t0 := time.Now()
	s.segMu.RLock()
	defer s.segMu.RUnlock()
	s.mu.RLock()
	st, seg, adm := newStats(s), s.seg, s.adm
	s.mu.RUnlock()
	st.scanSegment(s, seg, adm, workers)
	s.wm.Lock()
	defer s.wm.Unlock()
	var cs []Change
	s.hist.since(seg.Meta.Seq, func(e HEntry, a, b *Obj) { cs = append(cs, Change{e.Key, e.Act, a, b}) })
	st.apply(s, cs)
	st.built, st.took, st.seq = time.Now().Unix(), time.Since(t0), s.seq
	if old := s.stats.Load(); old != nil {
		old.mu.RLock()
		st.drift = old.diff(st)
		old.mu.RUnlock()
		log.Printf("kontrola statistik: %d odlišných hodnot z %d", st.drift, len(st.v))
	}
	s.stats.Store(st)
	log.Printf("statistiky: %d hodnot, %d území, %d klíčů, %d tagů za %s", len(st.v), len(st.list)-1, len(st.keys), len(st.pairs), st.took.Round(time.Millisecond))
}

// ---- Vývoj v čase: jeden řádek denně
type Trend struct {
	Day     string           `json:"day"`
	Metrics map[string]int64 `json:"metrics"`
	Keys    map[string]int32 `json:"keys"`
}

func (s *Store) loadTrend() {
	f, err := os.Open(s.dir + "/trend.jsonl")
	if err != nil {
		return
	}
	defer f.Close()
	d := json.NewDecoder(bufio.NewReader(f))
	for {
		var t Trend
		if d.Decode(&t) != nil {
			return
		}
		s.trend = append(s.trend, t)
	}
}

// saveDay uloží dnešní skóre všech území.
func (s *Store) saveDay() {
	s.backfill()
	st, now := s.stats.Load(), time.Now().In(zonePrague)
	if st == nil {
		return
	}
	st.mu.RLock()
	l := st.scores(now)
	st.mu.RUnlock()
	if err := s.saveScores(now.Format("2006-01-02"), l); err != nil {
		log.Printf("skóre se nepodařilo uložit: %v", err)
	}
}
func (s *Store) saveTrend() {
	st, day := s.stats.Load(), time.Now().In(zonePrague).Format("2006-01-02")
	s.trendMu.Lock()
	defer s.trendMu.Unlock()
	if st == nil || len(s.trend) > 0 && s.trend[len(s.trend)-1].Day == day {
		return
	}
	t := Trend{Day: day, Metrics: map[string]int64{}, Keys: map[string]int32{}}
	st.mu.RLock()
	for i, n := range st.names {
		if v := st.v[uint64(i)]; v != 0 {
			t.Metrics[n] = v
		}
	}
	for k, v := range st.keys {
		if n := v.N[0] + v.N[1] + v.N[2]; n >= 100 {
			t.Keys[k] = n
		}
	}
	st.mu.RUnlock()
	b, _ := json.Marshal(t)
	f, err := os.OpenFile(s.dir+"/trend.jsonl", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = f.Write(append(b, '\n'))
		f.Close()
	}
	if err != nil {
		log.Printf("vývoj se nepodařilo uložit: %v", err)
	}
	s.trend = append(s.trend, t)
}

// openStats načte uložené statistiky, jinak je spočítá.
func (s *Store) openStats() {
	s.loadTrend()
	t0 := time.Now()
	if err := s.loadStats(s.dir + "/stats.bin"); err != nil {
		if !os.IsNotExist(err) {
			log.Printf("statistiky se spočítají znovu: %v", err)
		}
		s.buildStats(max(1, runtime.GOMAXPROCS(0)-1))
		return
	}
	log.Printf("statistiky načtené za %s", time.Since(t0).Round(time.Millisecond))
}
func (s *Store) keepStats() {
	s.saveTrend()
	s.saveDay()
	for {
		n := time.Now().In(zonePrague)
		next := time.Date(n.Year(), n.Month(), n.Day(), 3, 30, 0, 0, zonePrague)
		if !next.After(n) {
			next = next.AddDate(0, 0, 1)
		}
		time.Sleep(time.Until(next))
		if s.paused.Load() {
			return
		}
		s.buildStats(1)
		s.saveTrend()
		s.saveDay()
		s.snapshot()
	}
}

// ---- Přispěvatelé: denní součty podle veřejných jmen v OSM
type Contrib struct {
	mu         sync.RWMutex
	f          *os.File
	seq, first int64
	days       map[string]map[string][3]int32 // den, jméno, [vzniklo, upraveno, smazáno]
	cs         map[int64]string
}
type contribLine struct {
	Seq int64               `json:"s"`
	Day string              `json:"d"`
	U   map[string][3]int32 `json:"u"`
	CS  map[int64]string    `json:"c"`
}

func openContrib(dir string) (*Contrib, error) {
	c := &Contrib{days: map[string]map[string][3]int32{}, cs: map[int64]string{}}
	f, err := os.OpenFile(dir+"/contrib.jsonl", os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	end, r := int64(0), bufio.NewReader(f)
	for {
		l, err := r.ReadBytes('\n')
		var x contribLine
		if err != nil || json.Unmarshal(l, &x) != nil {
			break // nedopsaný řádek po výpadku se zahodí
		}
		end += int64(len(l))
		c.add(x)
	}
	if err = f.Truncate(end); err == nil {
		_, err = f.Seek(end, 0)
	}
	c.f = f
	return c, err
}
func (c *Contrib) add(x contribLine) {
	if x.Seq <= c.seq {
		return
	}
	c.seq = x.Seq
	if c.first == 0 {
		c.first = x.Seq
	}

	d := c.days[x.Day]
	if d == nil {
		d = map[string][3]int32{}
		c.days[x.Day] = d
	}
	for u, n := range x.U {
		v := d[u]
		for i := range v {
			v[i] += n[i]
		}
		d[u] = v
	}
	for k, u := range x.CS {
		c.cs[k] = u
	}
}
func (c *Contrib) write(x contribLine) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(x.U) == 0 || x.Seq <= c.seq {
		return
	}
	b, _ := json.Marshal(x)
	if _, err := c.f.Write(append(b, '\n')); err != nil {
		log.Printf("přispěvatelé: %v", err)
	}
	c.add(x)
}
func (c *Contrib) user(cs int64) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cs[cs]
}

// ---- Zjednodušené obrysy území. Zjednodušují se celé hraniční úseky, takže sousedé na sebe dál navazují.
func simplify(l []Pt, tol float64) []Pt {
	if len(l) < 3 {
		return l
	}
	keep := make([]bool, len(l))
	keep[0], keep[len(l)-1] = true, true
	var rec func(a, b int)
	rec = func(a, b int) {
		best, at := tol, -1
		for i := a + 1; i < b; i++ {
			d := 0.0
			if l[a] == l[b] {
				d = distM(l[i], l[a])
			} else {
				d, _ = segDist(l[i], l[a], l[b])
			}
			if d > best {
				best, at = d, i
			}
		}
		if at > 0 {
			keep[at] = true
			rec(a, at)
			rec(at, b)
		}
	}
	rec(0, len(l)-1)
	out := make([]Pt, 0, 16)
	for i, k := range keep {
		if k {
			out = append(out, l[i])
		}
	}
	return out
}
func (s *Store) shape(a *Admin, tol float64) [][]Pt {
	o := s.Get(REL, a.ID)
	if o == nil {
		return nil
	}
	ls := s.lines(o)
	for i := range ls {
		ls[i] = simplify(slices.Clone(ls[i]), tol)
	}
	return rings(ls)
}
