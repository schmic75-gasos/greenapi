package main

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// ---- Dotaz běžnou češtinou. Žádná AI: pevný slovník druhů míst a pravidla, výsledek je proto předvídatelný.
type category struct {
	stems string
	tags  string
	label string
}

var categories = []category{
	{"kavarn cafe kafe", "amenity=cafe", "kavárny"}, {"restaurac jidlo obed vecer", "amenity=restaurant|fast_food|food_court", "restaurace"},
	{"hospod pivnic", "amenity=pub|bar|biergarten", "hospody"}, {"bar", "amenity=bar|pub", "bary"}, {"lekarn", "amenity=pharmacy", "lékárny"},
	{"nemocnic", "amenity=hospital", "nemocnice"}, {"lekar doktor ordinac", "amenity=doctors|clinic", "lékaři"}, {"zubar zubni", "amenity=dentist", "zubaři"},
	{"bankomat", "amenity=atm|bank", "bankomaty"}, {"bank", "amenity=bank", "banky"}, {"post", "amenity=post_office", "pošty"},
	{"cerpac benzin pump tankov", "amenity=fuel", "čerpací stanice"}, {"nabijec nabijen", "amenity=charging_station", "nabíjecí stanice"}, {"parkov", "amenity=parking", "parkoviště"},
	{"toalet wc zachod", "amenity=toilets", "toalety"}, {"skol", "amenity=school", "školy"}, {"skolk materska", "amenity=kindergarten", "školky"},
	{"knihovn", "amenity=library", "knihovny"}, {"divadl", "amenity=theatre", "divadla"}, {"kin", "amenity=cinema", "kina"}, {"polici", "amenity=police", "policie"},
	{"lavic", "amenity=bench", "lavičky"}, {"pitk pitn", "amenity=drinking_water", "pitná voda"}, {"kostel", "amenity=place_of_worship", "kostely"},
	{"supermarket", "shop=supermarket", "supermarkety"}, {"potravin vecerk", "shop=supermarket|convenience|grocery", "potraviny"}, {"pekarn peciv", "shop=bakery", "pekárny"},
	{"reznict maso", "shop=butcher", "řeznictví"}, {"drogeri", "shop=chemist", "drogerie"}, {"kadernic", "shop=hairdresser", "kadeřnictví"}, {"kvetin", "shop=florist", "květinářství"},
	{"obchod nakup", "shop", "obchody"}, {"hotel", "tourism=hotel", "hotely"}, {"ubytovan penzion", "tourism=hotel|guest_house|hostel|apartment|motel", "ubytování"},
	{"kemp", "tourism=camp_site", "kempy"}, {"muze", "tourism=museum", "muzea"}, {"vyhlid rozhledn", "tourism=viewpoint", "vyhlídky"},
	{"hrist", "leisure=playground|pitch", "hřiště"}, {"park", "leisure=park", "parky"}, {"koupal bazen plavec", "leisure=swimming_pool|swimming_area|sports_centre|water_park", "koupaliště"}, {"posilov fitness", "leisure=fitness_centre|fitness_station", "posilovny"},
	{"hrad zamek zamky", "historic=castle", "hrady a zámky"}, {"zastav", "highway=bus_stop", "zastávky"}, {"nadraz", "railway=station", "nádraží"}, {"pramen", "natural=spring", "prameny"},
}

type Ask struct {
	Understood string    `json:"understood"`
	Query      any       `json:"used"`
	Results    []*Place  `json:"results"`
	Route      *Leg      `json:"-"`
	Time       time.Time `json:"-"`
}
type askPlan struct {
	Tags    string  `json:"tags"`
	Place   string  `json:"place,omitempty"`
	From    string  `json:"from,omitempty"`
	To      string  `json:"to,omitempty"`
	Open    string  `json:"open,omitempty"`
	Minutes float64 `json:"minutes,omitempty"`
	Profile string  `json:"profile,omitempty"`
}

var reClock = regexp.MustCompile(`\b(?:v|ve|po|od)\s+(\d{1,2})(?::(\d{2}))?(?:\s*(?:hod|h)\b)?`)
var reMode = regexp.MustCompile(` (?:pesky|autem|na kole|jizdy|chuze|cesty)\b`)
var reMin = regexp.MustCompile(`(?:do|max(?:imalne)?|nejvys)\s+(\d{1,3})\s*min[a-z]*`)
var reRoute = regexp.MustCompile(`(?:na (?:trase|ceste)|po ceste|cestou|mezi)\s+(?:z |ze )?(.+?)\s+(?:do|a|az)\s+(.+?)(?:$|\s+(?:do \d|max|nejvys|otevr|ktere|s |bez))`)

func (s *Store) ask(text string, near *Pt, limit int) (*Ask, error) {
	low := " " + asciiLow(text) + " "
	pl := askPlan{Profile: "foot"}
	what := []string{}
	var cat *category
	// Delší kořen má přednost: „bankomat“ není „bank“
	best := 0
	words := tokens(low)
	for i := range categories {
		for _, st := range strings.Fields(categories[i].stems) {
			for _, w := range words {
				if strings.HasPrefix(w, st) && len(w) <= len(st)+5 && len(st) > best {
					best, cat = len(st), &categories[i]
				}
			}
		}
	}
	if cat == nil {
		return nil, fmt.Errorf("nerozumím, jaké místo hledáš. Zkus třeba „kavárny v Plzni otevřené v 18:00“")
	}
	pl.Tags = cat.tags
	what = append(what, cat.label)
	for _, x := range [][3]string{{"bezbarier", "wheelchair=yes", "bezbariérové"}, {"vozick", "wheelchair=yes", "bezbariérové"}, {"wifi", "internet_access=wlan|yes", "s wi-fi"}, {"zahradk", "outdoor_seating=yes", "se zahrádkou"}, {"venku", "outdoor_seating=yes", "s posezením venku"}, {"vegan", "diet:vegan=yes|only", "veganské"}, {"vegetar", "diet:vegetarian=yes|only", "vegetariánské"}, {"kart", "payment:cards=yes", "s platbou kartou"}, {"zdarma", "fee=no", "zdarma"}} {
		if strings.Contains(low, x[0]) {
			pl.Tags += "," + x[1]
			what = append(what, x[2])
		}
	}
	walk := strings.Contains(low, "pesky")
	if strings.Contains(low, "autem") || strings.Contains(low, "auto ") {
		pl.Profile = "car"
	} else if strings.Contains(low, " kole") || strings.Contains(low, " kolem") {
		pl.Profile = "bike"
	}
	low = reMode.ReplaceAllString(low, "")
	if m := reMin.FindStringSubmatch(low); m != nil {
		pl.Minutes, _ = toNum(m[1])
		low = strings.Replace(low, m[0], " ", 1)
	}
	now := time.Now().In(zonePrague)
	var at time.Time
	if strings.Contains(low, "otevr") {
		at = now
		if strings.Contains(low, "zitra") {
			at = at.AddDate(0, 0, 1)
		}
		if m := reClock.FindStringSubmatch(low); m != nil {
			h, _ := toNum(m[1])
			mi, _ := toNum(m[2])
			if h < 25 && mi < 60 {
				at = time.Date(at.Year(), at.Month(), at.Day(), int(h), int(mi), 0, 0, zonePrague)
				low = strings.Replace(low, m[0], " ", 1)
			}
		}
		pl.Open = at.Format("2006-01-02T15:04")
		what = append(what, "otevřené "+at.Format("2. 1. v 15:04"))
	}
	fs, err := parseTags(pl.Tags)
	if err != nil {
		return nil, err
	}
	keep := func(o *Obj) bool {
		if at.IsZero() {
			return true
		}
		v, ok := openAt(o.Get("opening_hours"), at)
		return ok && v
	}
	out := &Ask{}
	if m := reRoute.FindStringSubmatch(strings.TrimSpace(low) + " "); m != nil {
		a, b := s.findPlace(m[1], near), s.findPlace(m[2], near)
		if a == nil || b == nil {
			return nil, fmt.Errorf("nenašel jsem začátek nebo konec trasy")
		}
		if !walk && pl.Profile == "foot" {
			pl.Profile = "car"
		}
		if pl.Minutes == 0 {
			pl.Minutes = 5
		}
		pl.From, pl.To = a.Label, b.Label
		res, _, err := s.along(Pt{int32(a.Lat * 1e7), int32(a.Lon * 1e7)}, Pt{int32(b.Lat * 1e7), int32(b.Lon * 1e7)}, slices.Index(profName, pl.Profile), pl.Minutes*60, fs, keep, limit)
		if err != nil {
			return nil, err
		}
		for _, r := range res {
			out.Results = append(out.Results, r.Place)
		}
		out.Understood, out.Query = fmt.Sprintf("%s na trase %s – %s, zajížďka do %.0f min", strings.Join(what, ", "), a.Name, b.Name, pl.Minutes), pl
		return out, nil
	}
	if m := regexp.MustCompile(` (?:v|ve|na|u|od|z|ze|okolo|kolem|pobliz|blizko) ([a-z][a-z0-9 ]+?)(?: otevr| do | s | se | bez| ktere| zitra| dnes| ted|  |\s*$)`).FindStringSubmatch(strings.TrimRight(low, " ") + "  "); m != nil && !slices.Contains([]string{"okoli", "blizkosti", "kole", "mne", "me"}, strings.TrimSpace(m[1])) {
		p := s.findPlace(m[1], near)
		if p == nil {
			return nil, fmt.Errorf("místo „%s“ jsem nenašel", strings.TrimSpace(m[1]))
		}
		pl.Place = p.Label
		c := Pt{int32(math.Round(p.Lat * 1e7)), int32(math.Round(p.Lon * 1e7))}
		if pl.Minutes == 0 {
			what = append(what, "v místě "+p.Name)
			if adm := s.areaNamed(p, c); adm != nil && strings.HasPrefix(p.Kind, "place") {
				err := s.Scan(&Scan{Types: 7, Box: &adm.P.Box, Filters: fs, Deadline: time.Now().Add(5 * time.Second)}, func(h *Hit) bool {
					if o := h.Obj(); adm.P.has(h.Box.center()) && keep(o) {
						x := s.place(o, true)
						d := round(distM(c, h.Box.center()), 0)
						x.Dist = &d
						out.Results = append(out.Results, x)
					}
					return true
				})
				if err != nil {
					return nil, err
				}
				sort.Slice(out.Results, func(i, j int) bool { return *out.Results[i].Dist < *out.Results[j].Dist })
				out.Results = out.Results[:min(limit, len(out.Results))]
				out.Understood, out.Query = strings.Join(what, ", "), pl
				return out, nil
			}
		}
		near = &c
	} else if near == nil {
		return nil, fmt.Errorf("doplň místo, například „%s v Plzni“, nebo pošli svou polohu", cat.label)
	}
	if pl.Minutes > 0 {
		prof := slices.Index(profName, pl.Profile)
		if s.graph == nil {
			return nil, fmt.Errorf("silniční síť se ještě připravuje")
		}
		r, err := s.reachable(*near, prof, math.Min(pl.Minutes, 120)*60, false)
		if err != nil {
			return nil, err
		}
		in := keep
		keep = func(o *Obj) bool { return r.at(o.Box.center()) != inf && in(o) }
		out.Results, err = s.near(*near, fs, limit, boxSpan(r.Box), keep)
		what = append(what, fmt.Sprintf("do %.0f min (%s)", pl.Minutes, map[string]string{"foot": "pěšky", "car": "autem", "bike": "na kole"}[pl.Profile]))
		out.Understood, out.Query = strings.Join(what, ", "), pl
		return out, err
	}
	out.Results, err = s.near(*near, fs, limit, 30000, keep)
	out.Understood, out.Query = strings.Join(append(what, "nejblíž"), ", "), pl
	return out, err
}

// asciiLow odstraní diakritiku, ale nechá dvojtečky a čárky.
func asciiLow(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if f, ok := fold[r]; ok {
			b.WriteString(f)
		} else if r < 128 {
			if strings.ContainsRune(",?!.", r) {
				r = ' '
			}
			b.WriteRune(r)
		} else if r == '–' || r == '—' {
			b.WriteString(" a ")
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}
func (s *Store) areaNamed(p *Place, at Pt) *Admin {
	a := s.adm.at(at)
	for _, l := range []int{8, 9, 10, 5, 4} {
		if a[l] != nil && a[l].Name == p.Name {
			return a[l]
		}
	}
	return nil
}

// findPlace najde místo i ve skloňovaném tvaru („v Plzni“, „z Prahy“, „do Českých Budějovic“).
func (s *Store) findPlace(t string, near *Pt) *Place {
	t = strings.TrimSpace(t)
	o := SearchOpt{Near: near, Limit: 1}
	if l := s.search(t, SearchOpt{Near: near, Limit: 1, Kind: "place"}); len(l) > 0 && norm(l[0].Name) == norm(t) {
		return l[0]
	}
	want := strings.Fields(t)
	type cand struct {
		o *Obj
		s float64
	}
	var best cand
	s.Scan(&Scan{Types: 1 << NODE, Filters: []*Filter{{K: "place", Op: "~", V: "^(city|town|village|suburb|hamlet|quarter)$"}, {K: "name"}}, Deadline: time.Now().Add(time.Second)}, func(h *Hit) bool {
		x := h.Obj()
		n := tokens(x.Get("name"))
		if len(n) != len(want) {
			return true
		}
		e := 0.0
		for i := range n {
			c := 0
			for c < len(n[i]) && c < len(want[i]) && n[i][c] == want[i][c] {
				c++
			}
			rest := max(len(n[i]), len(want[i])) - c
			if c < 2 || rest > 4 || rest > c+1 {
				return true
			}
			e += float64(rest)
		}
		if sc := importance(x) - 9*e; best.o == nil || sc > best.s {
			best = cand{x, sc}
		}
		return true
	})
	if best.o != nil {
		return s.place(best.o, false)
	}
	if l := s.search(t, o); len(l) > 0 {
		return l[0]
	}
	return nil
}

// ---- Místa podél trasy s nejvyšší povolenou zajížďkou
type AlongHit struct {
	*Place
	Detour  float64 `json:"detour_s"`
	Arrival float64 `json:"arrival_s"`
}

func (s *Store) along(a, b Pt, prof int, detour float64, fs []*Filter, keep func(*Obj) bool, limit int) ([]AlongHit, *Leg, error) {
	if s.graph == nil {
		return nil, nil, fmt.Errorf("silniční síť se ještě připravuje")
	}
	sa, sb := s.snap(a, prof, 3000), s.snap(b, prof, 3000)
	if sa == nil || sb == nil {
		return nil, nil, errNoSnap
	}
	leg, err := s.leg(sa, sb, prof)
	if err != nil {
		return nil, nil, err
	}
	reach := min(12000, detour*[]float64{11, 4, 1.4}[prof]/2+150)
	type cand struct {
		o *Obj
		d float64
	}
	seen := map[uint64]bool{}
	var cs []cand
	for i := 0; i < len(leg.Geom); {
		box, j := emptyBox(), i
		for ; j < len(leg.Geom) && (j-i < 2 || boxSpan(box) < reach); j++ {
			box.add(leg.Geom[j])
		}
		part := leg.Geom[i:j]
		g := boxAround(box, reach)
		if err := s.Scan(&Scan{Types: 7, Box: &g, Filters: fs, Deadline: time.Now().Add(5 * time.Second)}, func(h *Hit) bool {
			if !seen[h.Key()] {
				if d := lineDist(h.Box.center(), part); d <= reach {
					if o := h.Obj(); keep == nil || keep(o) {
						seen[h.Key()] = true
						cs = append(cs, cand{o, d})
					}
				}
			}
			return true
		}); err != nil {
			return nil, nil, err
		}
		if j >= len(leg.Geom) {
			break
		}
		i = j - 1
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].d < cs[j].d })
	cs = cs[:min(len(cs), 400)]
	n := s.graph.net.Load()
	in, out := make([][]seed, len(cs)), make([][]seed, len(cs))
	for i, c := range cs {
		if x := s.snap(inner1(c.o), prof, 400); x != nil {
			in[i], out[i] = n.seeds(x, prof, 1), n.seeds(x, prof, 0)
		}
	}
	to, from := n.many(prof, 0, n.seeds(sa, prof, 0), in), n.many(prof, 1, n.seeds(sb, prof, 1), out)
	direct := n.many(prof, 0, n.seeds(sa, prof, 0), [][]seed{n.seeds(sb, prof, 1)})[0]
	res := []AlongHit{}
	for i, c := range cs {
		if to[i] == inf || from[i] == inf || direct == inf {
			continue
		}
		if e := (float64(to[i]) + float64(from[i]) - float64(direct)) / 1000; e <= detour {
			res = append(res, AlongHit{s.place(c.o, true), round(max(0, e), 0), round(float64(to[i])/1000, 0)})
		}
	}
	sort.SliceStable(res, func(i, j int) bool { return res[i].Detour < res[j].Detour })
	res = res[:min(len(res), limit)]
	sort.SliceStable(res, func(i, j int) bool { return res[i].Arrival < res[j].Arrival })
	return res, leg, nil
}
