package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ---- Týdenní přehled: co se v Česku nebo v jednom území zmapovalo od pondělí do neděle
type nameN struct {
	Name string  `json:"name"`
	N    float64 `json:"count"`
	ID   int64   `json:"id,omitempty"`
}
type newPlace struct {
	Name string  `json:"name"`
	Kind string  `json:"kind"`
	City string  `json:"city,omitempty"`
	Type string  `json:"type"`
	ID   int64   `json:"id"`
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
}
type Weekly struct {
	Week      string             `json:"week"`
	From      string             `json:"from"`
	To        string             `json:"to"`
	Area      string             `json:"area"`
	Partial   string             `json:"partial,omitempty"` // proč je přehled neúplný
	Changes   int                `json:"changes"`
	Actions   map[string]int     `json:"actions"`
	People    int                `json:"people"`
	New       map[string]float64 `json:"new"`
	Filled    map[string]float64 `json:"filled"`
	Removed   map[string]float64 `json:"removed"`
	Days      []nameN            `json:"days"`
	Top       []nameN            `json:"contributors"`
	Places    []nameN            `json:"municipalities"`
	Tags      []nameN            `json:"tags"`
	Opened    []newPlace         `json:"new_places"`
	Text      string             `json:"text"`
	Previous  string             `json:"previous,omitempty"`
	Next      string             `json:"next,omitempty"`
	Attribute string             `json:"attribution"`
}

var reWeek = regexp.MustCompile(`^(\d{4})-W(\d{2})$`)

func weekStart(w string) (time.Time, bool) {
	m := reWeek.FindStringSubmatch(w)
	if m == nil {
		return time.Time{}, false
	}
	var y, n int
	fmt.Sscan(m[1], &y)
	fmt.Sscan(m[2], &n)
	t := time.Date(y, 1, 4, 0, 0, 0, 0, zonePrague) // 4. leden je vždy v prvním týdnu
	t = t.AddDate(0, 0, -(int(t.Weekday())+6)%7+7*(n-1))
	return t, weekName(t) == w
}
func weekName(t time.Time) string {
	y, w := t.ISOWeek()
	return fmt.Sprintf("%d-W%02d", y, w)
}
func topN(m map[string]float64, n int) []nameN {
	l := []nameN{}
	for k, v := range m {
		l = append(l, nameN{Name: k, N: round(v, 1)})
	}
	sort.Slice(l, func(i, j int) bool { return l[i].N > l[j].N || l[i].N == l[j].N && l[i].Name < l[j].Name })
	return l[:min(n, len(l))]
}
func (s *Store) weekly(start time.Time, area *Admin) (*Weekly, error) {
	end := start.AddDate(0, 0, 7)
	w := &Weekly{Week: weekName(start), From: start.Format("2006-01-02"), To: end.AddDate(0, 0, -1).Format("2006-01-02"), Area: "Česko", Actions: map[string]int{}, New: map[string]float64{}, Filled: map[string]float64{}, Removed: map[string]float64{}, Days: []nameN{}, Opened: []newPlace{}, Attribute: attribution}
	if area != nil {
		w.Area = area.Name
	}
	switch {
	case s.seg0() > start.Unix()+3600:
		w.Partial = "záznam změn začíná až " + time.Unix(s.seg0(), 0).In(zonePrague).Format("2. 1. 2006")
	case s.time < end.Unix()-300:
		w.Partial = "týden ještě neskončil"
	}
	people, towns, tags, days := map[string]float64{}, map[string]float64{}, map[string]float64{}, map[string]float64{}
	ids := map[string]int64{}
	dl, n := time.Now().Add(20*time.Second), 0
	var e2 error
	s.hist.each(s.hist.after(start.Unix()), func(e HEntry) bool {
		if e.Time > end.Unix() {
			return false
		}
		if e.Act == 255 || e.Act == 4 || e.Box.empty() || area != nil && !area.P.has(e.Box.center()) {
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
		c := b
		if c == nil {
			c = a
		}
		if len(c.Tags) == 0 && (a == nil || len(a.Tags) == 0) {
			return true
		}
		at := s.adm.at(c.Box.center())
		if at[4] == nil || !at[4].CZ {
			return true
		}
		w.Changes++
		w.Actions[actName[e.Act]]++
		days[time.Unix(e.Time, 0).In(zonePrague).Format("2006-01-02")]++
		if e.Act < 3 {
			if u := s.user(c.CS); u != "" {
				people[u]++
			}
		}
		town := s.adm.cityRegion(at)
		if at[8] != nil {
			town = at[8].Name
			ids[town] = at[8].ID
		}
		if town != "" {
			k := town
			if at[5] != nil && at[5].Name != "" {
				k += " (" + strings.TrimPrefix(at[5].Name, "okres ") + ")"
			}
			towns[k]++
			ids[k] = ids[town]
		}
		road := func(o *Obj) bool { return o != nil && o.T == WAY && o.Get("highway") != "" }
		isPoi := func(o *Obj) bool {
			return o != nil && (o.Get("shop") != "" || business[o.Get("amenity")] || o.Get("tourism") != "")
		}
		kind := func(o *Obj, m map[string]float64) {
			switch {
			case road(o):
				m["roads_km"] += lineLen(o.Pts) / 1000
			case o.Get("building") != "":
				m["buildings"]++
			case isPoi(o):
				m["places"]++
			case o.Get("natural") == "tree":
				m["trees"]++
			case houseNumber(o) != "":
				m["addresses"]++
			default:
				m["other"]++
			}
		}
		switch {
		case a == nil:
			kind(b, w.New)
			if isPoi(b) && b.Get("name") != "" && len(w.Opened) < 400 {
				q := b.Box.center()
				w.Opened = append(w.Opened, newPlace{b.Get("name"), kindOf(b), town, typeName[b.T], b.ID, float64(q.Lat) / 1e7, float64(q.Lon) / 1e7})
			}
		case b == nil:
			kind(a, w.Removed)
		default:
			add := func(k string) bool { return a.Get(k) == "" && b.Get(k) != "" }
			if road(b) {
				m := lineLen(b.Pts) / 1000
				if add("surface") {
					w.Filled["surface_km"] += m
				}
				if add("lit") {
					w.Filled["lit_km"] += m
				}
				if add("maxspeed") {
					w.Filled["maxspeed_km"] += m
				}
			}
			if isPoi(b) {
				for _, k := range []string{"opening_hours", "wheelchair"} {
					if add(k) {
						w.Filled[k]++
					}
				}
			}
			if a.Get("building") == "yes" && b.Get("building") != "yes" && b.Get("building") != "" {
				w.Filled["building_type"]++
			}
		}
		if b != nil {
			for _, t := range b.Tags {
				if enumKeys[t.K] && (a == nil || a.Get(t.K) != t.V) {
					tags[t.K+"="+t.V]++
				}
			}
		}
		return true
	})
	if e2 != nil {
		return nil, e2
	}
	for d := start; d.Before(end); d = d.AddDate(0, 0, 1) {
		k := d.Format("2006-01-02")
		w.Days = append(w.Days, nameN{Name: k, N: days[k]})
	}
	w.People = len(people)
	w.Top, w.Places, w.Tags = topN(people, 20), topN(towns, 20), topN(tags, 20)
	for i := range w.Places {
		w.Places[i].ID = ids[w.Places[i].Name]
	}
	for _, m := range []map[string]float64{w.New, w.Filled, w.Removed} {
		for k, v := range m {
			m[k] = round(v, 1)
		}
	}
	if len(w.Opened) > 60 { // rovnoměrný výběr z celého týdne
		step, l := float64(len(w.Opened))/60, w.Opened
		w.Opened = nil
		for i := 0; i < 60; i++ {
			w.Opened = append(w.Opened, l[int(float64(i)*step)])
		}
	}
	prev, next := start.AddDate(0, 0, -7), end
	if prev.AddDate(0, 0, 7).Unix() > s.seg0() {
		w.Previous = weekName(prev)
	}
	if next.Unix() < s.time {
		w.Next = weekName(next)
	}
	w.Text = w.text(start, end)
	return w, nil
}
func czNum(f float64) string {
	s := fmt.Sprintf("%.0f", f)
	if f < 10 && f != float64(int(f)) {
		s = strings.Replace(fmt.Sprintf("%.1f", f), ".", ",", 1)
	}
	for i := len(s) - 3; i > 0 && !strings.Contains(s, ","); i -= 3 {
		s = s[:i] + " " + s[i:]
	}
	return s
}
func (w *Weekly) text(a, b time.Time) string {
	var l []string
	where := "v Česku"
	if w.Area != "Česko" {
		where = "– " + w.Area
	}
	l = append(l, fmt.Sprintf("Týden v OpenStreetMap %s, %s až %s", where, a.Format("2. 1."), b.AddDate(0, 0, -1).Format("2. 1. 2006")), "")
	l = append(l, fmt.Sprintf("%s změn od %s přispěvatelů.", czNum(float64(w.Changes)), czNum(float64(w.People))))
	list := func(head string, m map[string]float64, ks [][2]string) {
		var p []string
		for _, k := range ks {
			if m[k[0]] >= 1 {
				p = append(p, k[1]+": "+czNum(m[k[0]])+map[bool]string{true: " km"}[strings.HasSuffix(k[0], "_km")])
			}
		}
		if p != nil {
			l = append(l, head+" "+strings.Join(p, ", ")+".")
		}
	}
	list("Nově zakresleno:", w.New, [][2]string{{"roads_km", "cesty"}, {"buildings", "budovy"}, {"places", "obchody a služby"}, {"addresses", "adresy"}, {"trees", "stromy"}})
	list("Doplněno:", w.Filled, [][2]string{{"surface_km", "povrch"}, {"lit_km", "osvětlení"}, {"maxspeed_km", "rychlosti"}, {"opening_hours", "otevírací doby"}, {"building_type", "druhy budov"}, {"wheelchair", "bezbariérovost"}})
	names := func(x []nameN, n int) string {
		var p []string
		for _, y := range x[:min(n, len(x))] {
			p = append(p, y.Name)
		}
		return strings.Join(p, ", ")
	}
	if len(w.Places) > 1 {
		l = append(l, "Nejvíc se mapovalo: "+names(w.Places, 5)+".")
	}
	if len(w.Top) > 0 {
		l = append(l, "Nejaktivnější: "+names(w.Top, 5)+". Díky všem!")
	}
	if w.Partial != "" {
		l = append(l, "", "Pozor, přehled je neúplný: "+w.Partial+".")
	}
	return strings.Join(append(l, "", "Data © přispěvatelé OpenStreetMap, "+publicURL+"/tyden?week="+w.Week), "\n")
}

// weekOf použije uložený přehled, hotové celostátní týdny se počítají jen jednou.
func (sv *Server) weekOf(week string, area *Admin) (*Weekly, error) {
	start, ok := weekStart(week)
	if !ok {
		return nil, bad("week má tvar 2026-W51")
	}
	s := sv.s
	if start.AddDate(0, 0, 7).Unix() <= s.seg0() || start.Unix() > s.time {
		return nil, apiErr{code: 404, msg: "pro tento týden nejsou data, záznam změn začíná " + iso(s.seg0())}
	}
	path := s.dir + "/weekly/" + week + ".json"
	if area == nil {
		if b, err := os.ReadFile(path); err == nil {
			w := &Weekly{}
			if json.Unmarshal(b, w) == nil {
				if n := start.AddDate(0, 0, 7); n.Unix() < s.time {
					w.Next = weekName(n)
				}
				return w, nil
			}
		}
	}
	key := "week" + week
	if area != nil {
		key += itoa(area.ID)
	}
	v, err := sv.memo.get(key, 10*time.Minute, func() (any, error) { return s.weekly(start, area) })
	if err != nil {
		return nil, err
	}
	w := v.(*Weekly)
	if area == nil && s.time > start.AddDate(0, 0, 7).Unix()+3600 && !s.paused.Load() {
		if b, err := json.Marshal(w); err == nil && os.MkdirAll(s.dir+"/weekly", 0o755) == nil {
			os.WriteFile(path, b, 0o644)
		}
	}
	return w, nil
}
func (sv *Server) weeklyAPI(p Params, r *http.Request) (any, error) {
	week := p.Get("week")
	if week == "" {
		week = weekName(time.Unix(sv.s.time, 0).In(zonePrague))
	}
	var a *Admin
	if p.Get("area") != "" {
		st, err := sv.st()
		if err != nil {
			return nil, err
		}
		i, err := st.findArea(p, "area")
		if err != nil {
			return nil, err
		}
		a = st.list[i]
	}
	return sv.weekOf(week, a)
}
func (sv *Server) weeklyFeed(p Params, r *http.Request) (any, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<feed xmlns=\"http://www.w3.org/2005/Atom\" xml:lang=\"cs\">\n<title>Týden v českém OpenStreetMap</title>\n<id>%s/v1/weekly/feed</id>\n<link rel=\"self\" href=\"%s/v1/weekly/feed\"/>\n<link href=\"%s/tyden\"/>\n<updated>%s</updated>\n<author><name>GreenAPI</name></author>\n<rights>%s</rights>\n", publicURL, publicURL, publicURL, iso(sv.s.time), attribution)
	for t, n := time.Unix(sv.s.time, 0).In(zonePrague).AddDate(0, 0, -7), 0; n < 12; t, n = t.AddDate(0, 0, -7), n+1 {
		w, err := sv.weekOf(weekName(t), nil)
		if err != nil {
			break
		}
		st, _ := weekStart(w.Week)
		fmt.Fprintf(&b, "<entry><title>%s</title><id>tag:green.zdvac.cz,2026:weekly/%s</id><updated>%s</updated><link href=\"%s/tyden?week=%s\"/><content type=\"text\">%s</content></entry>\n", esc(strings.SplitN(w.Text, "\n", 2)[0]), w.Week, iso(st.AddDate(0, 0, 7).Unix()), publicURL, w.Week, esc(w.Text))
	}
	b.WriteString("</feed>\n")
	return rawBody{"application/atom+xml; charset=utf-8", []byte(b.String())}, nil
}
