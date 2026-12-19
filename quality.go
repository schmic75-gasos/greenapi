package main

import (
	"math"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---- Kvalita mapování: kolik z toho, co v mapě je, má vyplněné důležité údaje a je čerstvé.
// Neměří, kolik věcí v mapě chybí úplně, to z mapy samotné poznat nejde.
type qItem struct {
	Part   int // 0 silnice, 1 budovy, 2 místa, 3 čerstvost
	ID     string
	Name   string
	Weight float64
}

var qItems = []qItem{
	{0, "surface", "Povrch silnic", 12}, {0, "lit", "Osvětlení silnic", 5}, {0, "sidewalk", "Chodníky u silnic", 5}, {0, "tracktype", "Pevnost polních cest", 4}, {0, "path_surface", "Povrch chodníků a pěšin", 4},
	{1, "building_type", "Druh budovy", 15}, {1, "levels", "Počet podlaží", 10},
	{2, "opening_hours", "Otevírací doba podniků", 10}, {2, "contact", "Kontakt na podniky", 7}, {2, "address", "Adresa podniků", 7}, {2, "wheelchair", "Bezbariérovost podniků", 6},
	{3, "fresh", "Upraveno za poslední 4 roky", 15},
}
var qParts = []string{"roads", "buildings", "places", "freshness"}

type qSet struct { // čísla ukazatelů se hledají jednou, ne pro každé území
	num, den [12][]uint16
	inv      [12]bool
}

func (st *Stats) qualitySet(now time.Time) (q qSet) {
	fam := map[string][]uint16{}
	for i, n := range st.names {
		f, _, _ := strings.Cut(n, ":")
		fam[f] = append(fam[f], uint16(i))
	}
	one := func(n string) []uint16 {
		if i, ok := st.ids[n]; ok {
			return []uint16{i}
		}
		return nil
	}
	for i, f := range map[int][2]string{0: {"surfcar", "?"}, 1: {"lit", "?"}, 2: {"sidewalk", "?"}, 3: {"tracktype", "?"}, 4: {"surfpath", "?"}, 5: {"bld", "yes"}, 6: {"levels", "?"}} {
		q.num[i], q.den[i], q.inv[i] = one(f[0]+":"+f[1]), fam[f[0]], true
	}
	for i, n := range map[int]string{7: "opening_hours", 8: "contact", 9: "address", 10: "wheelchair"} {
		q.num[i], q.den[i] = one("quality:"+n), one("quality:all")
	}
	for k := 0; k < 4; k++ {
		q.num[11] = append(q.num[11], one("age:"+strconv.Itoa(now.Year()-k))...)
	}
	q.den[11] = fam["age"]
	return
}

// score vrátí celkové skóre, dílčí části a podíly jednotlivých položek (-1 = není co hodnotit).
func (st *Stats) score(q *qSet, i uint32) (total float64, parts [4]float64, share [12]float64) {
	var got, max_ [4]float64
	for k, it := range qItems {
		share[k] = -1
		d := st.sum(i, q.den[k])
		if d <= 0 {
			continue
		}
		v := float64(st.sum(i, q.num[k])) / float64(d)
		if q.inv[k] {
			v = 1 - v
		}
		share[k] = min(1, max(0, v))
		got[it.Part] += share[k] * it.Weight
		max_[it.Part] += it.Weight
	}
	g, m := 0.0, 0.0
	for k := range parts {
		parts[k] = -1
		if max_[k] > 0 {
			parts[k] = 100 * got[k] / max_[k]
			w := []float64{30, 25, 30, 15}[k] // chybějící položka nesmí zmenšit váhu celé části
			g, m = g+parts[k]*w, m+w
		}
	}
	if m == 0 {
		return -1, parts, share
	}
	return g / m, parts, share
}

// Denní skóre všech území, soubor na den, seřazený podle čísla území.
type scoreRec struct {
	ID uint32
	V  [5]uint16 // celek a čtyři části v desetinách, 65535 = není
	_  uint16
}

func (s *Store) scoreDays() (out []string) {
	es, _ := os.ReadDir(s.dir + "/scores")
	for _, e := range es {
		if n, ok := strings.CutSuffix(e.Name(), ".bin"); ok {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return
}
func (st *Stats) scores(now time.Time) []scoreRec {
	q := st.qualitySet(now)
	out := make([]scoreRec, 0, len(st.list))
	for i, a := range st.list {
		t, ps, _ := st.score(&q, uint32(i))
		r := scoreRec{}
		if a != nil {
			r.ID = uint32(a.ID)
		}
		for k, v := range [5]float64{t, ps[0], ps[1], ps[2], ps[3]} {
			r.V[k] = math.MaxUint16
			if v >= 0 {
				r.V[k] = uint16(math.Round(v * 10))
			}
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b scoreRec) int { return int(int64(a.ID) - int64(b.ID)) })
	return out
}
func (s *Store) saveScores(day string, l []scoreRec) error {
	if err := os.MkdirAll(s.dir+"/scores", 0o755); err != nil {
		return err
	}
	p := s.dir + "/scores/" + day + ".bin"
	if err := os.WriteFile(p+".new", sliceBytes(l), 0o644); err != nil {
		return err
	}
	return os.Rename(p+".new", p)
}
func (s *Store) readScores(day string) []scoreRec {
	b, err := os.ReadFile(s.dir + "/scores/" + day + ".bin")
	if err != nil {
		return nil
	}
	return fromBytes[scoreRec](b)
}
func findScore(l []scoreRec, id int64) (r scoreRec, ok bool) {
	i, ok := slices.BinarySearchFunc(l, uint32(id), func(r scoreRec, x uint32) int { return int(int64(r.ID) - int64(x)) })
	if ok {
		r = l[i]
	}
	return
}

// backfill dopočítá skóre ke dnům před zavedením: od dneška odečítá změny pozpátku.
func (s *Store) backfill() {
	if len(s.scoreDays()) > 0 || s.hist.n == 0 {
		return
	}
	s.wm.Lock()
	cur := s.stats.Load()
	if cur == nil {
		s.wm.Unlock()
		return
	}
	st := newStats(s)
	cur.mu.RLock()
	st.list, st.area = cur.list, cur.area
	c := cur.fork()
	c.v, c.names, c.ids, c.allow = cur.v, cur.names, cur.ids, cur.allow
	st.merge(c)
	cur.mu.RUnlock()
	type rev struct {
		t    int64
		a, b *Obj
	}
	var l []rev
	s.hist.since(0, func(e HEntry, a, b *Obj) {
		if e.Act != 4 {
			l = append(l, rev{e.Time, a, b})
		}
	})
	adm := s.adm
	s.wm.Unlock()
	day := time.Now().In(zonePrague)
	day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, zonePrague)
	none := func(*Obj) [][]Pt { return nil }
	for k := len(l) - 1; k >= 0; {
		for ; k >= 0 && l[k].t >= day.Unix(); k-- {
			if l[k].b != nil {
				_, known := st.rel[l[k].b.ID] // relaci přičtenou výš odečte one samo
				st.one(l[k].b, adm, -1, none, nil)
				if !known {
					st.relDrop(l[k].b, adm, none)
				}
			}
			if l[k].a != nil {
				st.one(l[k].a, adm, 1, none, nil)
			}
		}
		day = day.AddDate(0, 0, -1)
		s.saveScores(day.Format("2006-01-02"), st.scores(day)) // stav na konci předchozího dne
	}
}

// relDrop odečte relaci, kterou kopie statistik nemá zapamatovanou.
func (st *Stats) relDrop(o *Obj, adm *Admins, lines func(*Obj) [][]Pt) {
	if o.T == REL && !o.Box.empty() {
		if at, ok := st.at(adm, o.Box.center()); ok {
			st.put(at, st.parts(o, nil, lines), -1)
		}
	}
}

type qualityOut struct {
	Score *float64            `json:"score"`
	Parts map[string]*float64 `json:"parts"`
}

func tenth(v uint16) *float64 {
	if v == math.MaxUint16 {
		return nil
	}
	f := float64(v) / 10
	return &f
}
func (r scoreRec) out() qualityOut {
	q := qualityOut{Score: tenth(r.V[0]), Parts: map[string]*float64{}}
	for i, n := range qParts {
		q.Parts[n] = tenth(r.V[i+1])
	}
	return q
}
func (sv *Server) quality(p Params, r *http.Request) (any, error) {
	st, err := sv.st()
	if err != nil {
		return nil, err
	}
	i, err := st.findArea(p, "area")
	if err != nil {
		return nil, err
	}
	now := time.Now().In(zonePrague)
	st.mu.RLock()
	defer st.mu.RUnlock()
	q := st.qualitySet(now)
	total, parts, share := st.score(&q, i)
	type item struct {
		ID     string   `json:"id"`
		Part   string   `json:"part"`
		Name   string   `json:"name"`
		Weight float64  `json:"weight"`
		Share  *float64 `json:"share"`
	}
	items := []item{}
	for k, it := range qItems {
		x := item{it.ID, qParts[it.Part], it.Name, it.Weight, nil}
		if share[k] >= 0 {
			v := round(share[k]*100, 1)
			x.Share = &v
		}
		items = append(items, x)
	}
	cur := scoreRec{}
	for k, v := range [5]float64{total, parts[0], parts[1], parts[2], parts[3]} {
		cur.V[k] = math.MaxUint16
		if v >= 0 {
			cur.V[k] = uint16(math.Round(v * 10))
		}
	}
	type pt struct {
		Day string `json:"day"`
		qualityOut
	}
	id, days := int64(0), []pt{}
	if a := st.list[i]; a != nil {
		id = a.ID
	}
	all := sv.s.scoreDays()
	today := now.Format("2006-01-02")
	for _, d := range all[max(0, len(all)-366):] {
		if d == today {
			continue
		}
		if x, ok := findScore(sv.s.readScores(d), id); ok {
			days = append(days, pt{d, x.out()})
		}
	}
	days = append(days, pt{today, cur.out()})
	out := map[string]any{"area": st.areaOut(sv.s, i), "score": cur.out().Score, "parts": cur.out().Parts, "items": items, "days": days, "attribution": attribution}
	if a := st.list[i]; a != nil && a.Level >= 8 { // pořadí mezi stejnými územími v okrese i republice
		up := st.up(sv.s, i)
		rank := func(in uint32) map[string]int {
			pos, n := 1, 0
			for j, b := range st.list {
				if b == nil || b.Level != a.Level || in != 0 && !slices.Contains(st.up(sv.s, uint32(j)), in) {
					continue
				}
				if t, _, _ := st.score(&q, uint32(j)); t >= 0 {
					n++
					if t > total {
						pos++
					}
				}
			}
			return map[string]int{"position": pos, "of": n}
		}
		out["rank_country"] = rank(0)
		if len(up) > 1 {
			out["rank_district"] = rank(up[1])
		}
	}
	return out, nil
}

// qualityRank má stejný tvar řádků jako žebříček statistik. sort=change řadí podle zlepšení.
func (sv *Server) qualityRank(p Params, r *http.Request) (any, error) {
	st, err := sv.st()
	if err != nil {
		return nil, err
	}
	lvl, e1 := p.num("level", 8, 4, 10)
	lim, e2 := p.num("limit", 50, 1, 7000)
	back, e3 := p.num("days", 7, 1, 366)
	least, e4 := p.num("min_objects", 300, 0, 1e9)
	if e := errorsFirst(e1, e2, e3, e4); e != nil {
		return nil, e
	}
	in, err := st.findArea(p, "in")
	if err != nil {
		return nil, err
	}
	mode, part := p.Get("sort"), 0
	if mode != "" && mode != "score" && mode != "change" {
		return nil, bad("sort je score nebo change")
	}
	if v := p.Get("part"); v != "" {
		if part = slices.Index(qParts, v) + 1; part == 0 {
			return nil, bad("part je %s", strings.Join(qParts, ", "))
		}
	}
	now := time.Now().In(zonePrague)
	want, from := now.AddDate(0, 0, -int(back)).Format("2006-01-02"), ""
	today := now.Format("2006-01-02")
	for _, d := range sv.s.scoreDays() { // nejbližší den, který je k dispozici
		if d != today && (from == "" || d <= want) {
			from = d
		}
	}
	old := sv.s.readScores(from)
	st.mu.RLock()
	defer st.mu.RUnlock()
	q := st.qualitySet(now)
	age := q.den[11]
	type row struct {
		areaOut
		Value  float64  `json:"value"`
		Score  float64  `json:"score"`
		Change *float64 `json:"change"`
		Total  float64  `json:"total"`
		Base   float64  `json:"base"`
	}
	out := []row{}
	for i, a := range st.list {
		if a == nil || a.Level != int(lvl) || in != 0 && !slices.Contains(st.up(sv.s, uint32(i)), in) {
			continue
		}
		n := st.sum(uint32(i), age)
		if float64(n) < least {
			continue
		}
		t, ps, _ := st.score(&q, uint32(i))
		if part > 0 {
			t = ps[part-1]
		}
		if t < 0 {
			continue
		}
		x := row{areaOut: areaOut{ID: a.ID, Name: a.Name, Level: a.Level, Pop: a.Pop, KM2: round(a.KM2, 2)}, Score: round(t, 1), Total: round(t, 1), Base: float64(n)}
		x.Value = x.Score
		if o, ok := findScore(old, a.ID); ok && o.V[part] != math.MaxUint16 {
			d := round(t-float64(o.V[part])/10, 1)
			x.Change = &d
		}
		if mode == "change" {
			if x.Change == nil {
				continue
			}
			x.Value = *x.Change
		}
		out = append(out, x)
	}
	asc := p.Get("order") == "asc"
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Value != out[j].Value {
			return (out[i].Value < out[j].Value) == asc
		}
		return out[i].Base > out[j].Base
	})
	total := len(out)
	out = out[:min(len(out), int(lim))]
	for i := range out {
		if out[i].Level > 4 {
			if up := st.up(sv.s, st.area[out[i].ID]); len(up) > 0 {
				out[i].In = st.list[up[len(up)-1]].Name
			}
		}
	}
	return map[string]any{"count": total, "compared_to": from, "rows": out, "unit": "", "attribution": attribution}, nil
}
func errorsFirst(es ...error) error {
	for _, e := range es {
		if e != nil {
			return e
		}
	}
	return nil
}
