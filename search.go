package main

import (
	"math"
	"math/bits"
	"slices"
	"sort"
	"strings"
	"time"
)

// ---- Vyhledávání míst a adres
type Place struct {
	Type    string            `json:"type"`
	ID      int64             `json:"id"`
	Kind    string            `json:"kind"`
	Name    string            `json:"name,omitempty"`
	Label   string            `json:"label"`
	Lat     float64           `json:"lat"`
	Lon     float64           `json:"lon"`
	Dist    *float64          `json:"distance_m,omitempty"`
	Address map[string]string `json:"address,omitempty"`
	Tags    map[string]string `json:"tags,omitempty"`
	BBox    [4]float64        `json:"bbox"`
	Score   float64           `json:"score,omitempty"`
	obj     *Obj
}

var kindKeys = []string{"place", "amenity", "shop", "tourism", "leisure", "railway", "public_transport", "highway", "historic", "office", "natural", "waterway", "landuse", "building", "boundary", "craft", "aeroway", "healthcare", "man_made"}

func (s *Store) place(o *Obj, tags bool) *Place {
	p := inner1(o)
	if o.T == REL { // obec má určený střed, geometrický střed katastru bývá v polích
		for _, role := range []string{"label", "admin_centre"} {
			for _, m := range o.Mem {
				if m.T == NODE && m.Role == role {
					if n := s.Get(NODE, m.ID); n != nil {
						p = n.Pt
					}
				}
			}
		}
	}
	ll := func(q Pt) (float64, float64) { return float64(q.Lat) / 1e7, float64(q.Lon) / 1e7 }
	r := &Place{Type: typeName[o.T], ID: o.ID, Name: o.Get("name"), Address: map[string]string{}, obj: o}
	r.Lat, r.Lon = ll(p)
	r.BBox[0], r.BBox[1] = ll(Pt{o.Box.S, o.Box.W})
	r.BBox[2], r.BBox[3] = ll(Pt{o.Box.N, o.Box.E})
	for _, k := range kindKeys {
		if v := o.Get(k); v != "" {
			r.Kind = k + "=" + v
			break
		}
	}
	num := houseNumber(o)
	if r.Kind == "" && num != "" {
		r.Kind = "address"
	}
	a := s.adm.at(p)
	set := func(k, v string) {
		if v != "" {
			r.Address[k] = v
		}
	}
	for k, l := range map[string]int{"country": 2, "region": 4, "district": 5, "city": 8} {
		if a[l] != nil {
			set(k, a[l].Name)
		}
	}
	set("city", s.adm.cityRegion(a))
	if a[10] != nil {
		set("suburb", a[10].Name)
	}
	if o.Get("place") == "" {
		set("city", o.Get("addr:city"))
	}
	street := o.Get("addr:street")
	if street == "" && num != "" {
		street = o.Get("addr:place")
	}
	if o.Get("highway") != "" && street == "" {
		street = o.Get("name")
	}
	set("street", street)
	set("number", num)
	set("postcode", o.Get("addr:postcode"))
	var parts []string
	add := func(v string) {
		if v != "" && !slices.Contains(parts, v) {
			parts = append(parts, v)
		}
	}
	add(r.Name)
	if num != "" {
		add(strings.TrimSpace(street + " " + num))
	} else if r.Name == "" {
		add(street)
	}
	add(r.Address["city"])
	if o.Get("place") != "" || len(parts) < 2 {
		add(r.Address["district"])
	}
	r.Label = strings.Join(parts, ", ")
	if tags {
		r.Tags = map[string]string{}
		for _, t := range o.Tags {
			r.Tags[t.K] = t.V
		}
	}
	return r
}

// inner1 vrátí bod, který na objektu opravdu leží (u čáry její prostředek).
func inner1(o *Obj) Pt {
	if o.T == WAY && len(o.Pts) > 1 && !isArea(o) {
		half, d := lineLen(o.Pts)/2, 0.0
		for i := 1; i < len(o.Pts); i++ {
			if o.Pts[i].Lat == noCoord || o.Pts[i-1].Lat == noCoord {
				continue
			}
			l := distM(o.Pts[i-1], o.Pts[i])
			if d+l >= half && l > 0 {
				return lerp(o.Pts[i-1], o.Pts[i], (half-d)/l)
			}
			d += l
		}
	}
	return o.Box.center()
}
func houseNumber(o *Obj) string {
	if n := o.Get("addr:housenumber"); n != "" {
		return n
	}
	c, t := o.Get("addr:conscriptionnumber"), o.Get("addr:streetnumber")
	if c != "" && t != "" {
		return c + "/" + t
	}
	return c + t
}
func importance(o *Obj) float64 {
	switch o.Get("place") {
	case "city":
		return 75 + pop(o)
	case "town":
		return 62 + pop(o)
	case "village":
		return 50 + pop(o)
	case "suburb", "quarter", "borough":
		return 46
	case "hamlet", "neighbourhood":
		return 36
	case "":
	default:
		return 28
	}
	if o.T == REL && o.Get("boundary") == "administrative" {
		return 34
	}
	if o.Get("railway") == "platform" || o.Get("public_transport") == "platform" || o.Get("public_transport") == "stop_position" || o.Get("highway") == "bus_stop" {
		return 22
	}
	for _, k := range []string{"railway", "highway"} {
		if v := o.Get(k); v == "proposed" || v == "construction" || v == "disused" || v == "abandoned" || v == "razed" {
			return 6
		}
	}
	if o.Get("tourism") == "information" {
		return 20
	}
	if v := o.Get("amenity"); v == "university" || v == "hospital" || o.Get("natural") == "peak" && o.Get("wikidata") != "" || o.Get("historic") == "castle" {
		return 44
	}
	switch o.Get("railway") {
	case "station":
		return 44
	case "halt":
		return 36
	}
	switch {
	case o.Get("wikidata") != "" || o.Get("wikipedia") != "":
		return 40
	case o.Get("highway") != "" && o.T == WAY:
		return 33
	case o.Get("tourism") != "" || o.Get("historic") != "":
		return 31
	case o.Get("amenity") != "" || o.Get("shop") != "" || o.Get("leisure") != "":
		return 28
	case o.Get("type") == "route" || o.Get("type") == "associatedStreet" || o.Get("type") == "street":
		return 4
	}
	return 18
}
func pop(o *Obj) float64 {
	n, _ := toNum(o.Get("population"))
	return 3 * math.Log10(1+n)
}

type variant struct {
	w       string
	penalty float64
}

// variants: přesné slovo, rozepsané slovo, nebo slova s překlepem.
func (s *Store) variants(w string, prefix bool) []variant {
	t := s.seg.tok
	i, exact := slices.BinarySearch(t.Words, w)
	var out []variant
	if !exact && (len(s.dterm[term("n", w)]) > 0 || len(s.dterm[term("a", w)]) > 0) {
		exact = true
	}
	if exact {
		out = append(out, variant{w, 0})
	}
	if prefix && len(w) > 1 {
		var c []int
		for j := i; j < len(t.Words) && strings.HasPrefix(t.Words[j], w) && len(c) < 20000; j++ {
			if t.Words[j] != w {
				c = append(c, j)
			}
		}
		sort.Slice(c, func(a, b int) bool { return t.Count[c[a]] > t.Count[c[b]] })
		for _, j := range c[:min(len(c), 10)] {
			out = append(out, variant{t.Words[j], 2 + float64(len(t.Words[j])-len(w))*.3})
		}
	}
	if len(out) > 0 || len(w) < 4 || w[0] >= '0' && w[0] <= '9' {
		return out
	}
	lim := 1
	if len(w) > 6 {
		lim = 2
	}
	m := wordMask(w)
	type cand struct{ j, d int }
	var c []cand
	for j, x := range t.mask {
		if bits.OnesCount32(x&^m) > lim || bits.OnesCount32(m&^x) > lim {
			continue
		}
		if l := len(t.Words[j]) - len(w); l > lim || l < -lim {
			continue
		}
		if d := editDist(w, t.Words[j], lim); d <= lim {
			c = append(c, cand{j, d})
		}
	}
	sort.Slice(c, func(a, b int) bool {
		if c[a].d != c[b].d {
			return c[a].d < c[b].d
		}
		return t.Count[c[a].j] > t.Count[c[b].j]
	})
	for _, x := range c[:min(len(c), 6)] {
		out = append(out, variant{t.Words[x.j], float64(x.d) * 9})
	}
	return out
}

// editDist počítá i prohození sousedních písmen jako jednu chybu.
func editDist(a, b string, lim int) int {
	var p2, p1, p0 [64]int
	if len(a) > 60 || len(b) > 60 {
		return 99
	}
	for j := 0; j <= len(b); j++ {
		p1[j] = j
	}
	for i := 1; i <= len(a); i++ {
		p0[0] = i
		best := i
		for j := 1; j <= len(b); j++ {
			c := 1
			if a[i-1] == b[j-1] {
				c = 0
			}
			v := min(p1[j]+1, p0[j-1]+1, p1[j-1]+c)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				v = min(v, p2[j-2]+1)
			}
			p0[j] = v
			best = min(best, v)
		}
		if best > lim {
			return 99
		}
		p2, p1 = p1, p0
	}
	return p1[len(b)]
}

type SearchOpt struct {
	Near   *Pt
	Box    *Box
	Limit  int
	Prefix bool
	Tags   bool
	Kind   string // "place" = jen sídla
}

var stop = map[string]bool{"ulice": true, "ul": true, "cp": true, "cislo": true, "popisne": true, "c": true, "p": true, "psc": true}

func (s *Store) search(text string, o SearchOpt) []*Place {
	words := tokens(text)
	if len(words) > 1 {
		if w := slices.DeleteFunc(slices.Clone(words), func(x string) bool { return stop[x] }); len(w) > 0 {
			words = w
		}
	}
	if len(words) == 0 || len(words) > 12 {
		return nil
	}
	// Krátký začátek slova odpovídá tisícům slov, průchod by četl z disku. Stačí sídla a známá místa z paměti.
	if o.Prefix && len(words[len(words)-1]) <= 3 && o.Kind == "" && !o.Tags {
		if r := s.quickSearch(words, o); len(r) > 0 && 2*len(r) >= o.Limit {
			return r
		}
	}
	dl := time.Now().Add(1500 * time.Millisecond)
	res := s.searchWords(words, o, dl)
	if len(res) == 0 && len(words) > 1 { // vynechá postupně jedno slovo
		for i := range words {
			if time.Now().After(dl) {
				break
			}
			w := slices.Delete(slices.Clone(words), i, i+1)
			if len(w) == 1 && w[0][0] <= '9' {
				continue // samotné číslo domu nic neurčuje
			}
			for _, x := range s.searchWords(w, o, dl) { // vynechané číslo vadí méně než vynechané město nebo ulice
				if x.Score -= 25; words[i][0] <= '9' {
					x.Score += 18
				}
				res = append(res, x)
			}
		}
		sort.SliceStable(res, func(i, j int) bool { return res[i].Score > res[j].Score })
		res = res[:min(len(res), o.Limit)]
	}
	return res
}
func (s *Store) searchWords(words []string, o SearchOpt, dl time.Time) []*Place {
	type combo struct {
		w []string
		p float64
	}
	combos := []combo{{nil, 0}}
	digits := false
	for i, w := range words {
		vs := s.variants(w, o.Prefix && i == len(words)-1)
		if len(vs) == 0 {
			return nil
		}
		digits = digits || w[0] >= '0' && w[0] <= '9'
		var next []combo
		for _, c := range combos {
			for _, v := range vs {
				next = append(next, combo{append(slices.Clone(c.w), v.w), c.p + v.penalty})
			}
		}
		sort.SliceStable(next, func(a, b int) bool { return next[a].p < next[b].p })
		combos = next[:min(len(next), 24)]
	}
	type found struct {
		o    *Obj // jen tagy, na řazení
		full func() *Obj
		s    float64
	}
	best := map[uint64]found{}
	full := strings.Join(words, " ")
	for _, c := range combos {
		kinds := "pn"
		if digits {
			kinds = "apn"
		}
		if o.Kind == "place" {
			kinds = "p"
		}
		for _, k := range kinds {
			var ts []uint64
			for _, w := range c.w {
				ts = append(ts, term(string(k), w))
			}
			seen := 0
			s.Scan(&Scan{Types: 7, Box: o.Box, Terms: ts, Deadline: dl}, func(h *Hit) bool {
				x := h.Light()
				seen++
				if old, ok := best[h.Key()]; ok && old.s >= 100 {
					return seen < 4000
				}
				sc := importance(x) - c.p
				bonus := 0.0 // rozhoduje nejlépe odpovídající z názvů, třeba „Sněžka / Śnieżka“
				for _, k := range []string{"name", "name:cs", "alt_name", "short_name", "official_name"} {
					for _, v := range strings.FieldsFunc(x.Get(k), func(r rune) bool { return r == '/' || r == ';' }) {
						nt, inName := tokens(v), 0
						if len(nt) == 0 {
							continue
						}
						for _, w := range c.w {
							if slices.Contains(nt, w) {
								inName++
							}
						}
						b := 24*float64(inName)/float64(len(nt)) + 10*float64(inName)/float64(len(c.w))
						if strings.Join(nt, " ") == full {
							b += 14
						}
						if k != "name" && k != "name:cs" {
							b *= .8
						}
						bonus = max(bonus, b)
					}
				}
				sc += bonus
				if k == 'a' {
					hn := tokens(houseNumber(x))
					for _, w := range c.w {
						if w[0] <= '9' && slices.Contains(hn, w) {
							sc += 45
							if hn[len(hn)-1] == w { // lidé píší číslo orientační
								sc += 4
							}
							break
						}
					}
				}
				if o.Near != nil {
					sc -= min(34, 11*math.Log10(1+distM(*o.Near, x.Box.center())/1000))
				}
				if old, ok := best[h.Key()]; !ok {
					best[h.Key()] = found{x, h.Later(), sc}
				} else if sc > old.s {
					old.o, old.s = x, sc
					best[h.Key()] = old
				}
				return seen < 4000
			})
		}
		if c.p > 0 && len(best) >= o.Limit && !o.Prefix {
			break
		}
	}
	var l []found
	for _, f := range best {
		l = append(l, f)
	}
	slices.SortFunc(l, func(a, b found) int {
		if a.s != b.s {
			if a.s > b.s {
				return -1
			}
			return 1
		}
		return int(int64(a.o.Key()>>26) - int64(b.o.Key()>>26))
	})
	var out []*Place
	seen := map[string]Pt{}
	for _, f := range l {
		full := f.full()
		p := s.place(full, o.Tags)
		at := full.Box.center()
		far := 400.0
		if f.o.Get("highway") != "" || f.o.Get("place") != "" || f.o.Get("boundary") != "" {
			far = 15000 // ulice je rozsekaná na mnoho úseků, obec má bod i hranici
		}
		if q, ok := seen[p.Label]; ok && distM(q, at) < far {
			continue
		}
		seen[p.Label] = at
		p.Score = round(f.s, 1)
		if o.Near != nil {
			d := round(distM(*o.Near, at), 0)
			p.Dist = &d
		}
		if out = append(out, p); len(out) >= o.Limit {
			break
		}
	}
	return out
}

// near najde k nejbližších objektů: výřez se zdvojnásobuje, dokud není jisté, že nic bližšího nechybí.
func (s *Store) near(p Pt, fs []*Filter, k int, maxM float64, keep func(*Obj) bool) (out []*Place, err error) {
	type hit struct {
		o *Obj
		d float64
	}
	for r := min(150.0, maxM); ; r *= 2.5 {
		r = min(r, maxM)
		b := boxAround(Box{p.Lat, p.Lon, p.Lat, p.Lon}, r)
		var l []hit
		err = s.Scan(&Scan{Types: 7, Box: &b, Filters: fs, Deadline: time.Now().Add(5 * time.Second)}, func(h *Hit) bool {
			if boxDist(p, h.Box) > r {
				return true
			}
			o := h.Obj()
			if keep != nil && !keep(o) {
				return true
			}
			d := math.Inf(1)
			if a := isPolygon(o); a && o.Box.has(p) {
				if q := s.poly(o); q != nil && q.has(p) {
					d = 0
				}
			}
			for _, g := range s.lines(o) {
				d = min(d, lineDist(p, g))
			}
			if d <= r {
				l = append(l, hit{o, d})
			}
			return true
		})
		if err != nil {
			return nil, err
		}
		if len(l) >= k || r >= maxM {
			sort.Slice(l, func(i, j int) bool { return l[i].d < l[j].d })
			for _, h := range l[:min(k, len(l))] {
				x := s.place(h.o, true)
				d := round(h.d, 1)
				x.Dist = &d
				out = append(out, x)
			}
			return
		}
	}
}

type Reverse struct {
	Label   string            `json:"label"`
	Address map[string]string `json:"address"`
	Nearest *Place            `json:"nearest_address,omitempty"`
	Road    *Place            `json:"road,omitempty"`
	Place   *Place            `json:"place,omitempty"`
}

func (s *Store) reverse(p Pt) *Reverse {
	r := &Reverse{Address: map[string]string{}}
	a := s.adm.at(p)
	for k, l := range map[string]int{"country": 2, "region": 4, "district": 5, "city": 8, "suburb": 10} {
		if a[l] != nil {
			r.Address[k] = a[l].Name
		}
	}
	if c := s.adm.cityRegion(a); c != "" {
		r.Address["city"] = c
	}
	if l, _ := s.near(p, nil2("addr:housenumber"), 1, 400, nil); len(l) > 0 {
		r.Nearest = l[0]
	}
	if l, _ := s.near(p, []*Filter{{K: "highway"}, {K: "name"}}, 1, 400, func(o *Obj) bool { return o.T == WAY }); len(l) > 0 {
		r.Road = l[0]
	}
	if l, _ := s.near(p, []*Filter{{K: "place", Op: "~", V: "^(city|town|village|hamlet|suburb|quarter|neighbourhood|isolated_dwelling)$"}, {K: "name"}}, 1, 6000, func(o *Obj) bool { return o.T == NODE }); len(l) > 0 {
		r.Place = l[0]
	}
	switch {
	case r.Nearest != nil && *r.Nearest.Dist <= 60:
		r.Label = r.Nearest.Label
		for k, v := range r.Nearest.Address {
			r.Address[k] = v
		}
	case r.Road != nil:
		r.Address["street"] = r.Road.Name
		r.Label = r.Road.Label
	default:
		for _, l := range []int{10, 8, 5, 4} {
			if a[l] != nil {
				r.Label = a[l].Name
				break
			}
		}
	}
	return r
}
func nil2(k string) []*Filter { return []*Filter{{K: k}} }
