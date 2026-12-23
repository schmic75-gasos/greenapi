package main

import (
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// ---- Kontroly mapy. Hledají místa, která stojí za ověření, ne jisté chyby.
type Issue struct {
	Check string  `json:"check"`
	Type  string  `json:"type"`
	ID    int64   `json:"id"`
	Lat   float64 `json:"lat"`
	Lon   float64 `json:"lon"`
	Name  string  `json:"name,omitempty"`
	Text  string  `json:"text"`
	Other string  `json:"other,omitempty"`
	Dist  float64 `json:"distance_m,omitempty"`
}

var qaChecks = []struct{ ID, Name, Help string }{
	{"surface", "Silnice bez povrchu", "Doplň surface, třeba asphalt."},
	{"maxspeed", "Neobvyklý zápis rychlosti", "Rychlost se píše jen číslem nebo jako CZ:urban."},
	{"hours", "Podnik bez otevírací doby", "Doplň opening_hours, třeba Mo-Fr 08:00-18:00."},
	{"old", "Podnik dlouho neověřený", "Ověř, že ještě existuje, a případně uprav nebo přidej check_date."},
	{"typo", "Možný překlep", "Zápis se od běžného liší jedním písmenem."},
	{"deprecated", "Zastaralý tag", "Pro tento význam se dnes používá jiný tag."},
	{"fixme", "Poznámka k opravě", "Někdo si poznamenal, že tu něco chybí."},
	{"address", "Adresa bez ulice i místa", "Doplň addr:street nebo addr:place."},
	{"open_area", "Neuzavřená plocha", "Obrys budovy nebo plochy není uzavřený."},
	{"gap", "Nenapojená cesta", "Cesta končí těsně u jiné, ale nespojuje se s ní."},
	{"crossing", "Křížení bez uzlu", "Cesty se kříží, ale nemají společný uzel, most ani tunel."},
	{"duplicate", "Dvakrát zakreslené místo", "Dvě místa stejného jména a druhu jsou těsně u sebe."},
}
var deprecated = map[string]string{"landuse=farm": "landuse=farmland", "natural=marsh": "natural=wetland a wetland=marsh", "natural=land": "place=islet nebo island", "highway=unsurfaced": "highway=track nebo unclassified se surface", "highway=stile": "barrier=stile", "highway=gate": "barrier=gate", "highway=ford": "ford=yes", "shop=fishmonger": "shop=seafood", "shop=fish": "shop=seafood", "shop=organic": "organic=only u druhu obchodu", "power=station": "power=substation nebo plant", "power=sub_station": "power=substation", "tourism=bed_and_breakfast": "tourism=guest_house", "amenity=swimming_pool": "leisure=swimming_pool", "amenity=public_building": "building=public nebo office=government", "sport=football": "sport=soccer", "building=entrance": "entrance=yes", "waterway=riverbank": "natural=water a water=river", "barrier=wire_fence": "barrier=fence a fence_type=wire", "leisure=common": "leisure=park nebo landuse=grass", "amenity=gym": "leisure=fitness_centre", "shop=gambling": "leisure=gambling nebo shop=lottery", "highway=incline": "incline=*", "highway=abandoned": "abandoned:highway=*"}
var reSpeed = regexp.MustCompile(`^(\d{1,3}|none|walk|signals|variable|[A-Z]{2}:[a-z_0-9:]+)$`)

func (sv *Server) qa(p Params, r *http.Request) (any, error) {
	s := sv.s
	box, poly, name, _, _, err := sv.window(p)
	if err != nil {
		return nil, err
	}
	var near *Pt
	if p.Get("lat") != "" {
		at, err := p.pt("lat", "lon")
		if err != nil {
			return nil, err
		}
		near = &at
		if box == nil {
			rad, err := p.num("radius", 700, 20, 8000)
			if err != nil {
				return nil, err
			}
			b := boxAround(Box{at.Lat, at.Lon, at.Lat, at.Lon}, rad)
			box = &b
		}
	}
	if box == nil {
		return nil, bad("zadej bbox, area nebo lat a lon")
	}
	if km := distM(Pt{box.S, box.W}, Pt{box.S, box.E}) / 1000 * distM(Pt{box.S, box.W}, Pt{box.N, box.W}) / 1000; km > 1500 {
		return nil, apiErr{code: 413, msg: "oblast je příliš velká, přibliž mapu nebo zvol menší obec"}
	}
	lim, err := p.num("limit", 300, 1, 2000)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, c := range qaChecks {
		want[c.ID] = p.Get("checks") == ""
	}
	for _, c := range strings.Split(p.Get("checks"), ",") {
		if c = strings.TrimSpace(c); c == "" {
			continue
		}
		if _, ok := want[c]; !ok {
			return nil, bad("kontrolu „%s“ neznám", c)
		}
		want[c] = true
	}
	typo := map[string]string{}
	if want["typo"] {
		if v, err := sv.tagTypos(p, r); err == nil {
			for _, t := range v.(map[string]any)["typos"].([]typoRow) {
				if t.Value == "" {
					typo[t.Key] = t.Better
				} else {
					typo[t.Key+"="+t.Value] = t.Better
				}
			}
		}
	}
	found := map[string][]Issue{}
	put := func(check string, o *Obj, at Pt, text, other string) {
		if !want[check] || !box.has(at) || poly != nil && !poly.has(at) {
			return
		}
		x := Issue{Check: check, Type: typeName[o.T], ID: o.ID, Lat: float64(at.Lat) / 1e7, Lon: float64(at.Lon) / 1e7, Name: o.Get("name"), Text: text, Other: other}
		if near != nil {
			x.Dist = round(distM(*near, at), 0)
		}
		found[check] = append(found[check], x)
	}
	old := time.Now().AddDate(-6, 0, 0)
	var roads []*Obj
	places := map[string][]*Obj{}
	// Okolí o kousek větší, aby napojení na hraně výřezu nevypadalo jako chyba
	big := boxAround(*box, 60)
	err = s.Scan(&Scan{Types: 7, Box: &big, Deadline: time.Now().Add(12 * time.Second)}, func(h *Hit) bool {
		o := h.Obj()
		if len(o.Tags) == 0 {
			return true
		}
		at := inner1(o)
		hw := o.Get("highway")
		if o.T == WAY && hw != "" && len(o.Refs) > 1 {
			roads = append(roads, o)
			if carRoads[hw] && o.Get("surface") == "" && o.Get("area") != "yes" {
				put("surface", o, at, hw+" bez povrchu", "")
			}
			if v := o.Get("maxspeed"); v != "" && !reSpeed.MatchString(v) {
				put("maxspeed", o, at, "maxspeed="+v, "")
			}
		}
		if am := o.Get("amenity"); o.Get("shop") != "" && o.Get("shop") != "vacant" && o.Get("shop") != "no" || business[am] {
			if o.Get("opening_hours") == "" {
				put("hours", o, at, kindOf(o), "")
			}
			d := time.Unix(o.TS, 0)
			for _, k := range []string{"check_date", "check_date:opening_hours", "survey:date", "lastcheck"} {
				if t, err := time.Parse("2006-01-02", o.Get(k)); err == nil && t.After(d) {
					d = t
				}
			}
			if d.Before(old) {
				put("old", o, at, "naposledy upraveno "+d.Format("2. 1. 2006"), "")
			}
			if n := norm(o.Get("name")); n != "" {
				k := n + "|" + kindOf(o)
				places[k] = append(places[k], o)
			}
		}
		for _, t := range o.Tags {
			kv := t.K + "=" + t.V
			if b, ok := typo[t.K]; ok {
				put("typo", o, at, t.K+", běžně "+b, "")
			}
			if enumKeys[t.K] {
				if b, ok := typo[kv]; ok {
					put("typo", o, at, kv+", běžně "+b, "")
				}
				if b, ok := deprecated[kv]; ok {
					put("deprecated", o, at, kv+", dnes "+b, "")
				}
			}
			if l := strings.ToLower(t.K); l == "fixme" && t.V != "" {
				put("fixme", o, at, t.V, "")
			}
		}
		if o.Get("addr:housenumber")+o.Get("addr:conscriptionnumber") != "" && first(o, "addr:street", "addr:place", "addr:suburb", "addr:hamlet") == "" && o.T != REL {
			put("address", o, at, "číslo "+houseNumber(o), "")
		}
		if v := o.Get("building"); o.T == WAY && len(o.Refs) > 2 && o.Refs[0] != o.Refs[len(o.Refs)-1] && (v != "" && v != "no" || o.Get("landuse") != "") && hw == "" && o.Get("barrier") == "" && o.Get("railway") == "" {
			put("open_area", o, o.Pts[0], "obrys nekončí tam, kde začíná", "")
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	if want["gap"] || want["crossing"] {
		topology(roads, func(id int64) *Obj { return s.Get(NODE, id) }, func(check string, a, b *Obj, at Pt, d float64) {
			text := "kříží " + wayLabel(b)
			if check == "gap" {
				text = "končí " + strings.Replace(itoa(int64(math.Round(d*100))), "-", "", 1) + " cm od " + wayLabel(b)
			}
			put(check, a, at, text, "way/"+itoa(b.ID))
		})
	}
	for _, l := range places {
		for i, a := range l {
			for _, b := range l[:i] {
				if d := distM(a.Box.center(), b.Box.center()); d < 40 && (a.Get("addr:housenumber") == b.Get("addr:housenumber") || a.Get("addr:housenumber") == "" || b.Get("addr:housenumber") == "") {
					put("duplicate", a, a.Box.center(), "totéž je i "+typeName[b.T]+"/"+itoa(b.ID), typeName[b.T]+"/"+itoa(b.ID))
					break
				}
			}
		}
	}
	type sum struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Help  string `json:"help"`
		Count int    `json:"count"`
	}
	counts, out := []sum{}, []Issue{}
	for _, c := range qaChecks {
		l := found[c.ID]
		if want[c.ID] {
			counts = append(counts, sum{c.ID, c.Name, c.Help, len(l)})
		}
		sort.Slice(l, func(i, j int) bool {
			if l[i].Dist != l[j].Dist {
				return l[i].Dist < l[j].Dist
			}
			return l[i].ID < l[j].ID
		})
		out = append(out, l[:min(len(l), int(lim))]...)
	}
	if near != nil {
		sort.SliceStable(out, func(i, j int) bool { return out[i].Dist < out[j].Dist })
	}
	return map[string]any{"area": name, "checks": counts, "issues": out, "data_time": iso(s.time), "attribution": attribution}, nil
}
func wayLabel(o *Obj) string {
	if n := wayName(o); n != "" {
		return n
	}
	return o.Get("highway")
}

// topology najde cesty, které se kříží nebo končí těsně u jiné, a přitom nemají společný uzel.
func topology(roads []*Obj, node func(int64) *Obj, emit func(check string, a, b *Obj, at Pt, dist float64)) {
	type seg struct {
		o *Obj
		i int
	}
	const cell = 20000 // 0,002 stupně
	grid, use := map[[2]int32][]seg{}, map[int64]int{}
	flat := func(o *Obj) bool {
		for _, k := range []string{"bridge", "tunnel", "layer", "covered", "indoor", "level", "area", "location"} {
			if v := o.Get(k); v != "" && v != "no" && v != "0" {
				return false
			}
		}
		h := o.Get("highway")
		return !slices.Contains([]string{"proposed", "construction", "abandoned", "razed", "platform", "corridor", "elevator", "rest_area", "services", "raceway"}, h)
	}
	for _, o := range roads {
		for i, r := range o.Refs {
			if i == 0 || r != o.Refs[0] { // uzavřená cesta se sama sebe dotýká
				use[r]++
			} else {
				use[r] += 2
			}
		}
		if !flat(o) {
			continue
		}
		for i := 1; i < len(o.Pts); i++ {
			a, b := o.Pts[i-1], o.Pts[i]
			if a.Lat == noCoord || b.Lat == noCoord {
				continue
			}
			x := emptyBox()
			x.add(a)
			x.add(b)
			cellsOf(x, cell, func(c [2]int32) { grid[c] = append(grid[c], seg{o, i}) })
		}
	}
	type pair struct{ a, b int64 }
	seen := map[pair]bool{}
	shared := func(a, b *Obj) bool {
		for _, r := range a.Refs {
			if use[r] > 1 && slices.Contains(b.Refs, r) {
				return true
			}
		}
		return false
	}
	for _, l := range grid {
		for i, x := range l {
			for _, y := range l[:i] {
				if x.o == y.o {
					continue
				}
				a, b := x, y
				if a.o.ID > b.o.ID {
					a, b = b, a
				}
				a1, a2, b1, b2 := a.o.Refs[a.i-1], a.o.Refs[a.i], b.o.Refs[b.i-1], b.o.Refs[b.i]
				if a1 == b1 || a1 == b2 || a2 == b1 || a2 == b2 {
					continue
				}
				p, q, r, t := a.o.Pts[a.i-1], a.o.Pts[a.i], b.o.Pts[b.i-1], b.o.Pts[b.i]
				if !segCross(p, q, r, t) || seen[pair{a.o.ID, b.o.ID}] {
					continue
				}
				seen[pair{a.o.ID, b.o.ID}] = true
				// průsečík
				d1x, d1y, d2x, d2y := float64(q.Lon)-float64(p.Lon), float64(q.Lat)-float64(p.Lat), float64(t.Lon)-float64(r.Lon), float64(t.Lat)-float64(r.Lat)
				den := d1x*d2y - d1y*d2x
				if den == 0 {
					continue
				}
				f := ((float64(r.Lon)-float64(p.Lon))*d2y - (float64(r.Lat)-float64(p.Lat))*d2x) / den
				emit("crossing", a.o, b.o, lerp(p, q, f), 0)
			}
		}
	}
	for _, o := range roads {
		if !flat(o) {
			continue
		}
		for _, i := range []int{0, len(o.Refs) - 1} {
			at := o.Pts[i]
			if use[o.Refs[i]] > 1 || at.Lat == noCoord {
				continue
			}
			best, d := (*Obj)(nil), 2.5
			b := boxAround(Box{at.Lat, at.Lon, at.Lat, at.Lon}, 3)
			cellsOf(b, cell, func(c [2]int32) {
				for _, x := range grid[c] {
					if x.o != o {
						if e, _ := segDist(at, x.o.Pts[x.i-1], x.o.Pts[x.i]); e < d {
							best, d = x.o, e
						}
					}
				}
			})
			if best == nil || shared(o, best) {
				continue
			}
			if n := node(o.Refs[i]); n != nil && (n.Get("noexit") != "" || n.Get("barrier") != "" || n.Get("entrance") != "") {
				continue
			}
			emit("gap", o, best, at, d)
		}
	}
}
