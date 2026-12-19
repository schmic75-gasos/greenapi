package main

import (
	"math"
	"testing"
	"time"
)

func TestWeeks(t *testing.T) {
	for w, d := range map[string]string{"2026-W51": "2026-12-14", "2026-W53": "2026-12-28", "2027-W01": "2027-01-04", "2025-W01": "2024-12-30"} {
		if x, ok := weekStart(w); !ok || x.Format("2006-01-02") != d {
			t.Errorf("%s začíná %s, vyšlo %s", w, d, x)
		}
	}
	for _, w := range []string{"2026-W54", "2026-51", "x", "2025-W00"} {
		if _, ok := weekStart(w); ok {
			t.Errorf("%s není platný týden", w)
		}
	}
}

// Zpětně dopočítané skóre musí odpovídat skóre spočítanému nad skutečným starším stavem.
func TestQuality(t *testing.T) {
	s := openTest(t)
	s.dir = t.TempDir()
	s.buildStats(4)
	st := s.stats.Load()
	now := time.Now()
	q := st.qualitySet(now)
	var pl uint32
	for i, a := range st.list {
		if a != nil && a.Name == "Plzeň" && a.Level == 8 {
			pl = uint32(i)
		}
	}
	total, parts, share := st.score(&q, pl)
	if total < 5 || total > 95 {
		t.Fatal("skóre Plzně", total)
	}
	for k, it := range qItems {
		if share[k] < 0 || share[k] > 1 {
			t.Error(it.Name, share[k])
		}
	}
	p := func(n string) float64 { return float64(st.v[uint64(pl)<<12|uint64(st.ids[n])]) }
	if w := p("quality:opening_hours") / p("quality:all"); math.Abs(share[7]-w) > 1e-9 {
		t.Error("otevírací doby", share[7], w)
	}
	t.Logf("Plzeň %.1f, části %.1f", total, parts)
	s.backfill()
	days := s.scoreDays()
	if len(days) < 2 {
		t.Fatal("zpětné dny", days)
	}
	// Čerstvý výpočet nad segmentem (stav před všemi změnami) proti nejstaršímu dopočítanému dni
	b := newStats(s)
	b.allow = st.allow
	b.scanSegment(s, s.seg, s.adm, 4)
	d, err := time.ParseInLocation("2006-01-02", days[0], zonePrague)
	must(err)
	want, got := b.scores(d), s.readScores(days[0])
	diff := 0
	for _, w := range want {
		g, ok := findScore(got, int64(w.ID))
		for k := range w.V {
			if !ok || math.Abs(float64(w.V[k])-float64(g.V[k])) > 1 {
				diff++
				if diff < 4 {
					t.Log("liší se", w, g)
				}
				break
			}
		}
	}
	if diff > 0 {
		t.Errorf("zpětné skóre se liší u %d z %d území", diff, len(want))
	}
	start, _ := weekStart("2026-W51")
	w, err := s.weekly(start, nil)
	if err != nil || w.Changes < 100 || w.Actions["create"]+w.Actions["modify"]+w.Actions["delete"] != w.Changes || w.Partial == "" || w.New["buildings"] == 0 {
		t.Fatal("týdenní přehled", err, w)
	}
	sum := 0.0
	for _, x := range w.Days {
		sum += x.N
	}
	if int(sum) != w.Changes {
		t.Error("součet dnů nesedí", sum, w.Changes)
	}
	t.Log("\n" + w.Text)
}
