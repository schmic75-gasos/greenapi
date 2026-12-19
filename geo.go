package main

import (
	"math"
	"strings"
	"unicode"
)

const mPerUnit = 0.0111319490793 // metry na 1e-7 stupně šířky

func cosLat(lat int32) float64 { return math.Cos(float64(lat) * 1e-7 * math.Pi / 180) }
func distM(a, b Pt) float64 {
	dy := float64(int64(a.Lat) - int64(b.Lat))
	dx := float64(int64(a.Lon)-int64(b.Lon)) * cosLat(int32((int64(a.Lat)+int64(b.Lat))/2))
	return math.Sqrt(dx*dx+dy*dy) * mPerUnit
}
func boxAround(b Box, m float64) Box {
	d := m / mPerUnit
	e := d / math.Max(0.05, cosLat(b.center().Lat))
	cl := func(v, lim float64) int32 { return int32(math.Max(-lim, math.Min(lim, v))) }
	return Box{cl(float64(b.S)-d, 9e8), cl(float64(b.W)-e, 18e8), cl(float64(b.N)+d, 9e8), cl(float64(b.E)+e, 18e8)}
}

// segDist vrátí vzdálenost bodu od úsečky v metrech a polohu nejbližšího bodu na ní (0 až 1).
func segDist(p, a, b Pt) (float64, float64) {
	c := cosLat(p.Lat)
	ax, ay := float64(int64(a.Lon)-int64(p.Lon))*c, float64(int64(a.Lat)-int64(p.Lat))
	dx, dy := float64(int64(b.Lon)-int64(a.Lon))*c, float64(int64(b.Lat)-int64(a.Lat))
	t := 0.0
	if l := dx*dx + dy*dy; l > 0 {
		t = math.Max(0, math.Min(1, -(ax*dx+ay*dy)/l))
	}
	x, y := ax+t*dx, ay+t*dy
	return math.Sqrt(x*x+y*y) * mPerUnit, t
}
func lerp(a, b Pt, t float64) Pt {
	return Pt{a.Lat + int32(math.Round(t*float64(int64(b.Lat)-int64(a.Lat)))), a.Lon + int32(math.Round(t*float64(int64(b.Lon)-int64(a.Lon))))}
}
func lineDist(p Pt, pts []Pt) float64 {
	if len(pts) == 1 && pts[0].Lat != noCoord {
		return distM(p, pts[0])
	}
	d := math.Inf(1)
	for i := 1; i < len(pts); i++ {
		if pts[i].Lat != noCoord && pts[i-1].Lat != noCoord {
			if e, _ := segDist(p, pts[i-1], pts[i]); e < d {
				d = e
			}
		}
	}
	return d
}
func boxDist(p Pt, b Box) float64 {
	return distM(p, Pt{min(max(p.Lat, b.S), b.N), min(max(p.Lon, b.W), b.E)})
}
func segCross(a, b, c, d Pt) bool {
	o := func(p, q, r Pt) float64 {
		return (float64(q.Lon)-float64(p.Lon))*(float64(r.Lat)-float64(p.Lat)) - (float64(q.Lat)-float64(p.Lat))*(float64(r.Lon)-float64(p.Lon))
	}
	return (o(a, b, c) > 0) != (o(a, b, d) > 0) && (o(c, d, a) > 0) != (o(c, d, b) > 0)
}

// Poly je plocha jako množina hran v pásech podle šířky. Pravidlo sudá/lichá řeší ostrovy i díry bez skládání prstenců.
type Poly struct {
	Box   Box
	slabs [][][2]Pt
	h     float64
}

func newPoly(lines [][]Pt) *Poly {
	p := &Poly{Box: emptyBox()}
	n := 0
	for _, l := range lines {
		for _, q := range l {
			p.Box.add(q)
			n++
		}
	}
	if n < 3 || p.Box.empty() {
		return nil
	}
	k := min(max(n/8, 1), 1024)
	p.slabs, p.h = make([][][2]Pt, k), (float64(p.Box.N)-float64(p.Box.S)+1)/float64(k)
	for _, l := range lines {
		for i := 1; i < len(l); i++ {
			a, b := l[i-1], l[i]
			if a.Lat == noCoord || b.Lat == noCoord || a.Lat == b.Lat {
				continue
			}
			for s := p.slab(min(a.Lat, b.Lat)); s <= p.slab(max(a.Lat, b.Lat)); s++ {
				p.slabs[s] = append(p.slabs[s], [2]Pt{a, b})
			}
		}
	}
	return p
}
func (p *Poly) slab(lat int32) int {
	return min(len(p.slabs)-1, int((float64(lat)-float64(p.Box.S))/p.h))
}
func (p *Poly) has(q Pt) bool {
	if !p.Box.has(q) {
		return false
	}
	in := false
	for _, e := range p.slabs[p.slab(q.Lat)] {
		a, b := e[0], e[1]
		if (a.Lat > q.Lat) != (b.Lat > q.Lat) && float64(q.Lon)-float64(a.Lon) < (float64(b.Lon)-float64(a.Lon))*(float64(q.Lat)-float64(a.Lat))/(float64(b.Lat)-float64(a.Lat)) {
			in = !in
		}
	}
	return in
}
func (p *Poly) hitLine(l []Pt) bool {
	for _, q := range l {
		if q.Lat != noCoord && p.has(q) {
			return true
		}
	}
	for i := 1; i < len(l); i++ {
		a, b := l[i-1], l[i]
		if a.Lat == noCoord || b.Lat == noCoord || max(a.Lat, b.Lat) < p.Box.S || min(a.Lat, b.Lat) > p.Box.N {
			continue
		}
		for s := p.slab(max(min(a.Lat, b.Lat), p.Box.S)); s <= p.slab(min(max(a.Lat, b.Lat), p.Box.N)); s++ {
			for _, e := range p.slabs[s] {
				if segCross(a, b, e[0], e[1]) {
					return true
				}
			}
		}
	}
	return false
}

// rings spojí úseky do uzavřených prstenců pro výstup GeoJSON.
func rings(lines [][]Pt) (out [][]Pt) {
	ends, used := map[Pt][]int{}, make([]bool, len(lines))
	for i, l := range lines {
		if len(l) > 1 {
			ends[l[0]], ends[l[len(l)-1]] = append(ends[l[0]], i), append(ends[l[len(l)-1]], i)
		}
	}
	for i, l := range lines {
		if used[i] || len(l) < 2 {
			continue
		}
		used[i] = true
		r := append([]Pt{}, l...)
		for r[0] != r[len(r)-1] {
			t, found := r[len(r)-1], false
			for _, j := range ends[t] {
				if used[j] {
					continue
				}
				m := lines[j]
				used[j], found = true, true
				if m[0] == t {
					r = append(r, m[1:]...)
				} else {
					for k := len(m) - 2; k >= 0; k-- {
						r = append(r, m[k])
					}
				}
				break
			}
			if !found {
				break
			}
		}
		out = append(out, r)
	}
	return
}

// ringsArea sečte plochu prstenců. Prstenec uvnitř lichého počtu jiných je díra (Praha ve Středočeském kraji).
func ringsArea(rs [][]Pt) (a float64) {
	ps := make([]*Poly, len(rs))
	for i, r := range rs {
		if len(rs) > 1 {
			ps[i] = newPoly([][]Pt{r})
		}
	}
	for i, r := range rs {
		in, size := 0, math.Abs(ringArea(r))
		for j := range rs {
			if i != j && ps[j] != nil && math.Abs(ringArea(rs[j])) > size && ps[j].has(lerp(r[0], r[1], .5)) {
				in++
			}
		}
		if in%2 == 1 {
			size = -size
		}
		a += size
	}
	return math.Max(0, a)
}

// ringArea je kladná pro prstenec proti směru hodinových ručiček.
func ringArea(r []Pt) (a float64) {
	for i := 1; i < len(r); i++ {
		a -= (float64(r[i].Lon) - float64(r[i-1].Lon)) * (float64(r[i].Lat) + float64(r[i-1].Lat) - 2*float64(r[0].Lat)) / 2
	}
	return
}

// ---- Text bez diakritiky
var fold = func() map[rune]string {
	m := map[rune]string{'ß': "ss", 'ł': "l", 'ø': "o", 'æ': "ae", 'œ': "oe", 'đ': "d"}
	for k, v := range map[string]string{"a": "áàâäãåąăā", "c": "čćçĉ", "d": "ďð", "e": "éěèêëęēė", "g": "ğģ", "i": "íìîïīıį", "k": "ķ", "l": "ĺľļ", "n": "ňńñņ", "o": "óòôöõőō", "r": "řŕ", "s": "šśşșŝ", "t": "ťţț", "u": "úůùûüűūų", "y": "ýÿ", "z": "žźż"} {
		for _, r := range v {
			m[r] = k
		}
	}
	return m
}()

func tokens(s string) (out []string) {
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			out = append(out, b.String())
			b.Reset()
		}
	}
	for _, r := range s {
		if r < 128 {
			switch {
			case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
				b.WriteByte(byte(r))
			case r >= 'A' && r <= 'Z':
				b.WriteByte(byte(r + 32))
			case r == '\'':
			default:
				flush()
			}
			continue
		}
		r = unicode.ToLower(r)
		if f, ok := fold[r]; ok {
			b.WriteString(f)
		} else if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return
}
func norm(s string) string { return strings.Join(tokens(s), " ") }

// ---- Správní území: rychlá odpověď na "ve které obci to leží"
type Admin struct {
	ID    int64
	Level int
	Name  string
	P     *Poly
	CZ    bool // kraj České republiky podle kódu NUTS
	Pop   int64
	KM2   float64
}
type Admins struct {
	list []*Admin
	grid map[[2]int32][]*Admin
}

const gridSize = 500000 // 0,05 stupně

func cellsOf(b Box, size int32, fn func([2]int32)) {
	for y := floorDiv(b.S, size); y <= floorDiv(b.N, size); y++ {
		for x := floorDiv(b.W, size); x <= floorDiv(b.E, size); x++ {
			fn([2]int32{y, x})
		}
	}
}
func floorDiv(a, b int32) int32 {
	q := a / b
	if a%b < 0 {
		q--
	}
	return q
}
func isAdmin(o *Obj) int {
	if o.T != REL || o.Get("boundary") != "administrative" || o.Get("name") == "" {
		return 0
	}
	l := o.Get("admin_level")
	if len(l) == 1 && l >= "2" && l <= "9" {
		return int(l[0] - '0')
	}
	if l == "10" {
		return 10
	}
	return 0
}
func newAdmins(rels []*Obj, way func(int64) []Pt) *Admins {
	a := &Admins{grid: map[[2]int32][]*Admin{}}
	for _, o := range rels {
		var lines [][]Pt
		for _, m := range o.Mem {
			if m.T == WAY && m.Role != "subarea" {
				if l := way(m.ID); l != nil {
					lines = append(lines, l)
				}
			}
		}
		// Neúplná hranice na okraji výřezu by dávala nesmysly.
		for _, r := range rings(lines) {
			if r[0] != r[len(r)-1] {
				lines = nil
			}
		}
		if p := newPoly(lines); p != nil {
			x := &Admin{ID: o.ID, Level: isAdmin(o), Name: o.Get("name"), P: p, CZ: strings.HasPrefix(o.Get("ref:nuts")+o.Get("ref:nuts:3"), "CZ")}
			if n, ok := toNum(o.Get("population")); ok {
				x.Pop = int64(n)
			}
			x.KM2 = ringsArea(rings(lines)) * mPerUnit * mPerUnit * cosLat(p.Box.center().Lat) / 1e6

			a.list = append(a.list, x)
			cellsOf(p.Box, gridSize, func(c [2]int32) { a.grid[c] = append(a.grid[c], x) })
		}
	}
	return a
}

// at vrátí území od nejmenšího (část obce) po největší.
func (a *Admins) at(p Pt) (out [11]*Admin) {
	for _, x := range a.grid[[2]int32{floorDiv(p.Lat, gridSize), floorDiv(p.Lon, gridSize)}] {
		if out[x.Level] == nil && x.P.has(p) {
			out[x.Level] = x
		}
	}
	return
}

// cityRegion: Praha je kraj i obec zároveň, vlastní hranici obce v datech nemá.
func (a *Admins) cityRegion(at [11]*Admin) string {
	if r := at[4]; r != nil && at[8] == nil && !strings.Contains(strings.ToLower(r.Name), "kraj") && r.Name != "Vysočina" {
		return strings.TrimPrefix(r.Name, "Hlavní město ")
	}
	return ""
}
func (a *Admins) city(p Pt) string {
	for _, x := range a.grid[[2]int32{floorDiv(p.Lat, gridSize), floorDiv(p.Lon, gridSize)}] {
		if x.Level == 8 && x.P.has(p) {
			return x.Name
		}
	}
	return a.cityRegion(a.at(p))
}
