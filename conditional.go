package main

import (
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// ---- Časová a podmíněná omezení (klíče *:conditional): „no @ (Mo-Fr 22:00-06:00)“, „no @ (2026 Jul 1-2026 Aug 15)“,
// „no_left_turn @ (05:00-19:00)“, „30 @ (Mo-Fr 07:00-17:00)“, „no @ (weight > 7.5)“.
// Trasa se nejdřív spočítá bez nich, pak se zkontroluje, kudy a kdy vede, a případně se přepočítá s vyloučením
// toho, co v danou chvíli platí. Podmínky, kterým nerozumíme (mokro, sníh, zima), se neuplatní.

type condRule struct {
	Value, Cond string
}

// parseCond rozdělí „hodnota @ (podmínka); hodnota @ podmínka“.
func parseCond(v string) (out []condRule) {
	depth, start := 0, 0
	var parts []string
	for i, r := range v {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ';':
			if depth == 0 {
				parts = append(parts, v[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, v[start:])
	for _, p := range parts {
		val, cond, ok := strings.Cut(p, "@")
		if !ok {
			continue
		}
		cond = strings.TrimSpace(cond)
		if strings.HasPrefix(cond, "(") && strings.HasSuffix(cond, ")") {
			cond = cond[1 : len(cond)-1]
		}
		out = append(out, condRule{strings.TrimSpace(val), strings.TrimSpace(cond)})
	}
	return
}

// Vehicle: rozměry vozidla pro podmínky typu „weight > 7.5“. Nula = neznámé, použije se běžné osobní auto.
type Vehicle struct {
	Weight, Height, Width, Length, Axle float64 // t, m
}

var defaultCar = Vehicle{Weight: 1.8, Height: 1.6, Width: 1.9, Length: 4.6, Axle: 1}

var reCmp = regexp.MustCompile(`^(weight|maxweight|height|maxheight|width|maxwidth|length|maxlength|axleload|maxaxleload)\s*(<=|>=|<|>|=)\s*([\d.,]+)`)

// condActive: platí podmínka v čase t pro vozidlo veh? known = podmínce rozumíme.
func condActive(cond string, t time.Time, veh Vehicle) (active, known bool) {
	active, known = true, true
	for _, part := range strings.Split(cond, " AND ") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		a, k := condPart(part, t, veh)
		if !k {
			return false, false
		}
		active = active && a
	}
	return
}

func condPart(p string, t time.Time, veh Vehicle) (bool, bool) {
	low := strings.ToLower(p)
	if m := reCmp.FindStringSubmatch(low); m != nil {
		x, _ := strconv.ParseFloat(strings.ReplaceAll(m[3], ",", "."), 64)
		var v float64
		switch strings.TrimPrefix(m[1], "max") {
		case "weight":
			v = veh.Weight
		case "height":
			v = veh.Height
		case "width":
			v = veh.Width
		case "length":
			v = veh.Length
		case "axleload":
			v = veh.Axle
		}
		switch m[2] {
		case "<":
			return v < x, true
		case "<=":
			return v <= x, true
		case ">":
			return v > x, true
		case ">=":
			return v >= x, true
		}
		return v == x, true
	}
	switch low {
	case "wet", "snow", "winter", "summer", "fog", "ice", "occupants>1", "hgv", "trailer":
		return false, false
	}
	return timeActive(p, t)
}

var months = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}

// Rozsah dat na začátku podmínky: „2026 Jul 1-2026 Aug 15“, „Jul 1-Aug 15“, „Nov-Mar“, „Dec 24“, „2025 May 01-2025 Jun 22“
var reDates = regexp.MustCompile(`^(?:(\d{4})\s+)?([A-Za-z]{3})[a-z]*(?:\s+(\d{1,2}))?(?:\s*-\s*(?:(\d{4})\s+)?(?:([A-Za-z]{3})[a-z]*)?(?:\s*(\d{1,2}))?)?(?:\s*[:,]?\s+|$)`)

func timeActive(p string, t time.Time) (bool, bool) {
	t = t.In(zonePrague)
	rest := strings.TrimSpace(p)
	if m := reDates.FindStringSubmatchIndex(rest); m != nil && months[strings.ToLower(rest[m[4]:m[5]])] != 0 {
		g := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return rest[m[2*i]:m[2*i+1]]
		}
		y1, mo1, d1, y2, mo2, d2 := g(1), months[strings.ToLower(g(2))], g(3), g(4), months[strings.ToLower(g(5))], g(6)
		day := func(s string, def int) int {
			if s == "" {
				return def
			}
			v, _ := strconv.Atoi(s)
			return v
		}
		year := func(s string) int {
			if s == "" {
				return 0
			}
			v, _ := strconv.Atoi(s)
			return v
		}
		from := [3]int{year(y1), int(mo1), day(d1, 1)}
		var to [3]int
		switch {
		case g(5) == "" && g(6) == "" && !strings.Contains(rest[m[0]:m[1]], "-"): // jediný den nebo měsíc
			to = [3]int{from[0], from[1], day(d1, 31)}
		case g(5) == "": // „Jul 1-15“
			to = [3]int{year(y2), from[1], day(d2, 31)}
			if to[0] == 0 {
				to[0] = from[0]
			}
		default:
			to = [3]int{year(y2), int(mo2), day(d2, 31)}
			if to[0] == 0 && from[0] != 0 {
				to[0] = from[0]
			}
		}
		cur := [3]int{t.Year(), int(t.Month()), t.Day()}
		key := func(d [3]int, y int) int { return y*10000 + d[1]*100 + d[2] }
		in := false
		if from[0] != 0 { // s rokem: absolutní rozsah
			in = key(cur, cur[0]) >= key(from, from[0]) && key(cur, cur[0]) <= key(to, to[0])
		} else { // bez roku: každý rok, i přes Nový rok
			c, f, e := key(cur, 0), key(from, 0), key(to, 0)
			in = f <= e && c >= f && c <= e || f > e && (c >= f || c <= e)
		}
		if !in {
			return false, true
		}
		rest = strings.TrimSpace(rest[m[1]:])
		if rest == "" {
			return true, true
		}
	}
	if rest == "" {
		return true, true
	}
	// dny a časy: stejná pravidla jako otevírací doba; samotné dny bez času platí celý den
	if !strings.ContainsAny(rest, "0123456789") {
		rest += " 00:00-24:00"
	}
	open, ok := openAt(rest, t)
	return open, ok
}

// ---- Rejstřík: všechny cesty a zákazy odbočení s podmíněnými klíči. Obnovuje se každých 10 minut.
type condWay struct {
	Key   string // access, motor_vehicle, oneway, maxspeed…
	Rules []condRule
}
type condTurn struct {
	Rel           int64
	From, Via, To int64
	Key           string
	Rules         []condRule
}
type CondIndex struct {
	ways  map[int64][]condWay
	turns map[int64][]condTurn // podle cesty „from“
	built time.Time
}

var reCondKey = regexp.MustCompile(`^(access|vehicle|motor_vehicle|motorcar|hgv|bicycle|foot|oneway|maxspeed):conditional$`)
var reTurnKey = regexp.MustCompile(`^restriction(:motorcar|:motor_vehicle)?:conditional$`)

func (s *Store) buildCond() {
	t0 := time.Now()
	ci := &CondIndex{ways: map[int64][]condWay{}, turns: map[int64][]condTurn{}, built: t0}
	s.mu.RLock()
	s.Scan(&Scan{Types: 1 << WAY, Filters: []*Filter{{K: "highway"}, {Op: "~", V: ".", KeyRe: reCondKey}}}, func(h *Hit) bool {
		o := h.Obj()
		for _, t := range o.Tags {
			if m := reCondKey.FindStringSubmatch(t.K); m != nil {
				if r := parseCond(t.V); len(r) > 0 {
					ci.ways[o.ID] = append(ci.ways[o.ID], condWay{m[1], r})
				}
			}
		}
		return true
	})
	s.Scan(&Scan{Types: 1 << REL, Filters: []*Filter{{K: "type", Op: "=", V: "restriction"}, {Op: "~", V: ".", KeyRe: reTurnKey}}}, func(h *Hit) bool {
		o := h.Obj()
		for _, k := range []string{"restriction:conditional", "restriction:motorcar:conditional", "restriction:motor_vehicle:conditional"} {
			r := parseCond(o.Get(k))
			if len(r) == 0 {
				continue
			}
			ct := condTurn{Rel: o.ID, Key: k, Rules: r}
			for _, m := range o.Mem {
				switch {
				case m.Role == "from" && m.T == WAY:
					ct.From = m.ID
				case m.Role == "via" && m.T == NODE:
					ct.Via = m.ID
				case m.Role == "to" && m.T == WAY:
					ct.To = m.ID
				}
			}
			if ct.From != 0 && ct.To != 0 && ct.Via != 0 {
				ci.turns[ct.From] = append(ci.turns[ct.From], ct)
			}
		}
		return true
	})
	// cesty značených turistických tras (parametr marked=true)
	marked := map[int64]bool{}
	s.Scan(&Scan{Types: 1 << REL, Filters: []*Filter{{K: "type", Op: "=", V: "route"}, {K: "route", Op: "~", V: "^(hiking|foot|walking)$"}}}, func(h *Hit) bool {
		for _, m := range h.Obj().Mem {
			if m.T == WAY {
				marked[m.ID] = true
			}
		}
		return true
	})
	s.mu.RUnlock()
	markedSet.Store(&marked)
	s.cond.Store(ci)
	n := 0
	for _, l := range ci.turns {
		n += len(l)
	}
	log.Printf("časová omezení: %d cest, %d zákazů odbočení za %s", len(ci.ways), n, time.Since(t0).Round(time.Millisecond))
}

func (s *Store) keepCond() {
	for {
		s.buildCond()
		time.Sleep(10 * time.Minute)
		if s.paused.Load() {
			return
		}
	}
}

// Hodnoty přístupu, které průjezd zakazují (pro průjezd trasou)
var forbidValue = map[string]bool{"no": true, "private": true, "delivery": true, "destination": true, "customers": true, "agricultural": true,
	"forestry": true, "permit": true, "emergency": true, "psv": true, "bus": true, "official": true, "military": true, "discouraged": false}

// Klíče od nejobecnějšího po nejpřesnější: přesnější vyhrává
var accessKeys = [3][]string{
	CAR:  {"access", "vehicle", "motor_vehicle", "motorcar"},
	BIKE: {"access", "vehicle", "bicycle"},
	FOOT: {"access", "foot"},
}

// Hit: co na cestě v danou chvíli platí
type condHit struct {
	Way   int64   `json:"way"`
	Name  string  `json:"name,omitempty"`
	Rel   int64   `json:"relation,omitempty"`
	Tag   string  `json:"tag"`
	Value string  `json:"value"`
	Cond  string  `json:"condition"`
	At    string  `json:"at"`
	Speed float64 `json:"-"`
	Dir   int8    `json:"-"` // jednosměrka: 1 zakázáno po směru cesty, -1 proti
	To    int64   `json:"-"` // zákaz odbočení: na kterou cestu
}

// wayHit: zakazuje cesta průjezd v čase t a směru fwd? Vrací i časovou rychlost.
func (ci *CondIndex) wayHit(way int64, prof int, t time.Time, veh Vehicle, fwd, hgv bool) (hit *condHit, speed *condHit) {
	rules := ci.ways[way]
	if len(rules) == 0 {
		return nil, nil
	}
	keys := accessKeys[prof]
	if hgv && prof == CAR {
		keys = append(append([]string{}, keys...), "hgv")
	}
	best := -1
	for _, cw := range rules {
		rank := -1
		for i, k := range keys {
			if cw.Key == k {
				rank = i
			}
		}
		for _, r := range cw.Rules {
			act, known := condActive(r.Cond, t, veh)
			if !known || !act {
				continue
			}
			at := t.In(zonePrague).Format("2006-01-02T15:04")
			switch {
			case rank >= 0 && rank > best:
				best = rank
				if forbidValue[r.Value] {
					hit = &condHit{Way: way, Tag: cw.Key + ":conditional", Value: r.Value, Cond: r.Cond, At: at}
				} else {
					hit = nil // přesnější klíč povoluje
				}
			case cw.Key == "oneway" && prof != FOOT:
				if (r.Value == "yes" || r.Value == "true" || r.Value == "1") && !fwd || r.Value == "-1" && fwd {
					hit = &condHit{Way: way, Tag: "oneway:conditional", Value: r.Value, Cond: r.Cond, At: at, Dir: map[bool]int8{true: 1, false: -1}[fwd]}
				}
			case cw.Key == "maxspeed" && prof == CAR:
				if v, err := strconv.ParseFloat(strings.TrimSpace(r.Value), 64); err == nil && v > 0 {
					speed = &condHit{Way: way, Tag: "maxspeed:conditional", Value: r.Value, Cond: r.Cond, At: at, Speed: v}
				}
			}
		}
	}
	return
}

func (ci *CondIndex) turnHit(from, to int64, t time.Time, veh Vehicle) *condHit {
	for _, ct := range ci.turns[from] {
		for _, r := range ct.Rules {
			act, known := condActive(r.Cond, t, veh)
			if !known || !act {
				continue
			}
			only := strings.HasPrefix(r.Value, "only_")
			if !only && !strings.HasPrefix(r.Value, "no_") {
				continue
			}
			if (ct.To == to) != only {
				return &condHit{Way: from, Rel: ct.Rel, Tag: ct.Key, Value: r.Value, Cond: r.Cond, At: t.In(zonePrague).Format("2006-01-02T15:04"), To: to}
			}
		}
	}
	return nil
}

// check projde trasu v pořadí, v jakém se jede, a vrátí, co v době průjezdu jednotlivých cest platí.
func (ci *CondIndex) check(legs []*Leg, prof int, depart time.Time, veh Vehicle, hgv bool) (out []condHit) {
	off := 0.0
	var prev int64
	for _, l := range legs {
		for _, ps := range l.Seq {
			t := depart.Add(time.Duration((off + ps.Sec) * float64(time.Second)))
			if prev != 0 && prev != ps.Way && prof == CAR {
				if h := ci.turnHit(prev, ps.Way, t, veh); h != nil {
					out = append(out, *h)
				}
			}
			hit, speed := ci.wayHit(ps.Way, prof, t, veh, ps.Fwd, hgv)
			if hit != nil {
				out = append(out, *hit)
			}
			if speed != nil {
				out = append(out, *speed)
			}
			prev = ps.Way
		}
		off += l.Sec
	}
	return
}

// applyCond promítne omezení do parametrů hledání. Vrací false, když už v nich je.
func (o *RouteOpt) applyCond(h condHit) bool {
	switch {
	case h.Speed > 0:
		if o.speedCap == nil {
			o.speedCap = map[int64]float64{}
		}
		if c, ok := o.speedCap[h.Way]; ok && c <= h.Speed {
			return false
		}
		o.speedCap[h.Way] = h.Speed
	case h.Dir != 0:
		if o.dirBlock == nil {
			o.dirBlock = map[int64]int8{}
		}
		if o.dirBlock[h.Way] == h.Dir {
			return false
		}
		o.dirBlock[h.Way] = h.Dir
	default:
		w := h.Way
		if h.To != 0 { // zákaz odbočení: nepojede se na cílovou cestu
			w = h.To
		}
		if o.ways == nil {
			o.ways = map[int64]bool{}
		}
		if o.ways[w] {
			return false
		}
		o.ways[w] = true
	}
	return true
}

// vehicle: rozměry z parametrů trasy (height, weight…), jinak běžné osobní auto.
// Výška a šířka jsou v RouteOpt v decimetrech, délka, hmotnost a náprava v polovinách metru a tuny.
func (o *RouteOpt) vehicle() Vehicle {
	v := defaultCar
	if o.hgv {
		v = Vehicle{Weight: 18, Height: 3.8, Width: 2.55, Length: 12, Axle: 10}
	}
	if o.height > 0 {
		v.Height = float64(o.height) / 10
	}
	if o.width > 0 {
		v.Width = float64(o.width) / 10
	}
	if o.length > 0 {
		v.Length = float64(o.length) / 2
	}
	if o.weight > 0 {
		v.Weight = float64(o.weight) / 2
	}
	if o.axle > 0 {
		v.Axle = float64(o.axle) / 2
	}
	return v
}

var markedSet atomic.Pointer[map[int64]bool]

func markedWay(id int64) bool {
	m := markedSet.Load()
	return m != nil && (*m)[id]
}
