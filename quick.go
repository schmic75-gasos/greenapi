package main

import (
	"log"
	"math"
	"slices"
	"strings"
	"time"
)

// ---- Rychlé našeptávání: sídla a významná místa drží v paměti hotová.
// Krátká předpona („pr“, „plz“) odpovídá tisícům slov a průchod segmentem by četl
// rozházené kousky z disku. Tady je odpověď vždy jen v paměti.

type quickEntry struct {
	words []string // slova ze všech názvů
	imp   float64
	at    Pt
	p     Place
}
type QuickIndex struct {
	list  []quickEntry
	built time.Time
}

const quickTags = "place=city|town|village|suburb|quarter|borough|hamlet|neighbourhood|isolated_dwelling|locality,railway=station|halt,historic=castle,amenity=university|hospital,natural=peak"

// buildQuick projde jen objekty s vybranými tagy (index je najde přímo) a připraví odpovědi.
func (s *Store) buildQuick() {
	t0 := time.Now()
	q := &QuickIndex{built: t0}
	for _, f := range strings.Split(quickTags, ",") {
		fs, err := parseTags(f)
		if err != nil {
			continue
		}
		s.mu.RLock()
		err = s.Scan(&Scan{Types: 7, Filters: fs}, func(h *Hit) bool {
			o := h.Obj()
			if o.Get("natural") == "peak" && o.Get("wikidata") == "" {
				return true // jen známé vrcholy
			}
			if o.Get("name") == "" {
				return true
			}
			var ws []string
			for _, k := range []string{"name", "name:cs", "alt_name", "short_name", "official_name"} {
				for _, v := range strings.FieldsFunc(o.Get(k), func(r rune) bool { return r == '/' || r == ';' }) {
					for _, w := range tokens(v) {
						if !slices.Contains(ws, w) {
							ws = append(ws, w)
						}
					}
				}
			}
			if len(ws) == 0 {
				return true
			}
			p := s.place(o, false)
			p.obj = nil
			q.list = append(q.list, quickEntry{ws, importance(o), o.Box.center(), *p})
			return true
		})
		s.mu.RUnlock()
		if err != nil {
			log.Printf("rychlé našeptávání: %v", err)
			return
		}
	}
	// vyšší důležitost dřív, hledání pak může skončit, jakmile nic lepšího nepřijde
	slices.SortStableFunc(q.list, func(a, b quickEntry) int {
		switch {
		case a.imp > b.imp:
			return -1
		case a.imp < b.imp:
			return 1
		}
		return 0
	})
	s.quick.Store(q)
	log.Printf("rychlé našeptávání: %d míst za %s", len(q.list), time.Since(t0).Round(time.Millisecond))
}

func (s *Store) keepQuick() {
	for {
		s.buildQuick()
		time.Sleep(24 * time.Hour)
		if s.paused.Load() {
			return
		}
	}
}

// quickSearch: všechna slova kromě posledního musí v názvu být celá, poslední stačí začátkem.
// Vrací nil, když index ještě není hotový.
func (s *Store) quickSearch(words []string, o SearchOpt) []*Place {
	q := s.quick.Load()
	if q == nil || len(words) == 0 {
		return nil
	}
	last := words[len(words)-1]
	type hit struct {
		e  *quickEntry
		sc float64
	}
	var hits []hit
	for i := range q.list {
		e := &q.list[i]
		if o.Box != nil && !o.Box.has(e.at) {
			continue
		}
		ok, ext := true, 0
		for k, w := range words {
			found := false
			for _, x := range e.words {
				if x == w || k == len(words)-1 && strings.HasPrefix(x, last) {
					found = true
					if x != w {
						ext = len(x) - len(w)
					}
					break
				}
			}
			if !found {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		sc := e.imp - float64(ext)*.3
		if ext == 0 {
			sc += 10
		}
		if len(words) >= len(e.words) {
			sc += 14 // celý název
		}
		if o.Near != nil {
			sc -= min(34, 11*math.Log10(1+distM(*o.Near, e.at)/1000))
		}
		hits = append(hits, hit{e, sc})
	}
	slices.SortStableFunc(hits, func(a, b hit) int {
		switch {
		case a.sc > b.sc:
			return -1
		case a.sc < b.sc:
			return 1
		}
		return 0
	})
	out := []*Place{}
	seen := map[string]bool{}
	for _, h := range hits {
		if seen[h.e.p.Label] {
			continue
		}
		seen[h.e.p.Label] = true
		p := h.e.p
		p.Score = round(h.sc, 1)
		if o.Near != nil {
			d := round(distM(*o.Near, h.e.at), 0)
			p.Dist = &d
		}
		if out = append(out, &p); len(out) >= o.Limit {
			break
		}
	}
	return out
}
