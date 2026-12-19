package main

import (
	"encoding/binary"
	"math"
	"math/rand"
	"net/url"
	"os"
	"testing"
	"time"
)

// hillDEM je umělý terén: rovina 300 m, uprostřed každé dlaždice kopec do 800 m.
func hillDEM(t *testing.T) *DEM {
	d := &DEM{tiles: map[[2]int][]byte{}}
	b := make([]byte, demN*demN*2)
	for r := 0; r < demN; r++ {
		for c := 0; c < demN; c++ {
			x, y := float64(c-demN/2)/500, float64(r-demN/2)/500
			binary.BigEndian.PutUint16(b[2*(r*demN+c):], uint16(300+500*math.Exp(-x*x-y*y)+20*math.Sin(x*9)*math.Cos(y*7)))
		}
	}
	for la := 48; la < 51; la++ {
		for lo := 12; lo < 15; lo++ {
			d.tiles[[2]int{la, lo}] = b
		}
	}
	return d
}
func TestElevation(t *testing.T) {
	d := hillDEM(t)
	if h := d.at(Pt{495000000, 135000000}); math.Abs(h-800) > 2 {
		t.Errorf("vrchol má 800 m, vyšlo %.1f", h)
	}
	if h := d.at(Pt{600000000, 135000000}); !math.IsNaN(h) {
		t.Error("mimo model nemá být výška")
	}
	a, b := Pt{495000000, 132000000}, Pt{495000000, 138000000}
	dist, h := d.sample([]Pt{a, b}, 100)
	up, down := climb(h, 3)
	if math.Abs(dist[len(dist)-1]-distM(a, b)) > 1 || len(h) < 400 || up < 480 || math.Abs(up-down) > 40 {
		t.Errorf("profil přes kopec: %d bodů, stoupání %.0f, klesání %.0f, délka %.0f", len(h), up, down, dist[len(dist)-1])
	}
	if u, dn := climb([]float64{100, 101, 100, 101.5, 100}, 3); u != 0 || dn != 0 {
		t.Error("šum se nemá počítat jako stoupání")
	}
}

// A* s odhadem z předpočítaných buněk musí dát stejnou cenu jako úplné prohledání, pro jakákoli přání.
func TestCustomRoutes(t *testing.T) {
	src := os.Getenv("GREEN_DATA")
	if src == "" {
		t.Skip("GREEN_DATA není nastaveno")
	}
	s, err := openStore(src)
	must(err)
	s.dem = hillDEM(t)
	s.graph = buildGraph(s)
	n, r := s.graph.net.Load(), rand.New(rand.NewSource(3))
	var all []Pt
	for _, l := range n.leaves {
		for i := 0; i < len(l.pts); i += 41 {
			all = append(all, l.pts[i])
		}
	}
	sets := []struct{ prof, q string }{{"car", "avoid=motorway"}, {"car", "exclude=motorway,toll,unpaved"}, {"car", "type=shortest"}, {"car", "type=balanced&avoid=main"}, {"car", "height=3.5&weight=12&hgv=true"}, {"car", "max_speed=60&hills=5"}, {"car", "avoid_areas=49.74,13.38,4000"},
		{"bike", "bike=road&hills=3"}, {"bike", "bike=mtb&prefer=unpaved"}, {"bike", "bike=ebike&avoid=main&prefer=cycleway"}, {"bike", "speed=25&type=balanced"}, {"bike", "bike=gravel&speed=12"}, {"foot", "wheelchair=true"}, {"foot", "speed=7&avoid=steps,unlit"}, {"foot", "hills=10&prefer=lit,paved"}, {"foot", "type=shortest"}}
	done, none, work := 0, 0, 0
	var fast, slow time.Duration
	for k := 0; k < 160; k++ {
		c := sets[k%len(sets)]
		v, _ := url.ParseQuery("profile=" + c.prof + "&" + c.q)
		p := Params{v}
		prof, _ := p.profile()
		o, err := p.routeOpts(prof)
		if err != nil {
			t.Fatal(c.q, err)
		}
		a, b := s.snap(all[r.Intn(len(all))], prof, 500), s.snap(all[r.Intn(len(all))], prof, 500)
		if a == nil || b == nil {
			continue
		}
		sa, sb := n.seedsFor(a, prof, 0, o), n.seedsFor(b, prof, 1, o)
		if len(sa) == 0 || len(sb) == 0 {
			continue
		}
		t0 := time.Now()
		d, hops, first, last, w, err := n.custom(o, sa, sb, time.Now().Add(time.Minute))
		fast += time.Since(t0)
		work += w
		if err != nil {
			t.Fatal(c.q, err)
		}
		t0 = time.Now()
		q := newSearch(n, prof)
		q.cust = o
		q.start(0, sa)
		want := uint32(inf)
		for {
			v, e, ok := q.step(0, true)
			if !ok || e >= want {
				break
			}
			for _, x := range sb {
				if x.v == v {
					want = min(want, e+x.cost)
				}
			}
		}
		pool.Put(q)
		slow += time.Since(t0)
		if d != want {
			t.Fatalf("%s %s: s odhadem %d, úplné %d", c.prof, c.q, d, want)
		}
		if d == inf {
			none++
			continue
		}
		done++
		at := first
		for _, h := range hops {
			l := n.leaves[h.from>>localBits]
			if h.from != at || l.attr[h.e.Way].Flags&o.exclude != 0 || o.height > 0 && l.attr[h.e.Way].Height > 0 && l.attr[h.e.Way].Height < o.height {
				t.Fatal("trasa je přerušená nebo vede zakázanou cestou", c.q)
			}
			at = h.to
		}
		if at != last {
			t.Fatal("trasa nekončí v cíli")
		}
		leg, err := s.legFor(a, b, prof, o)
		if err != nil || leg.M < distM(a.At, b.At)-5 || leg.Sec <= 0 {
			t.Fatal("sestavení trasy", c.q, err, leg)
		}
	}
	if done < 100 {
		t.Fatal("málo tras", done)
	}
	t.Logf("%d tras přesně, %d bez cesty, s odhadem %v, úplné %v, uzavřeno průměrně %d vrcholů", done, none, fast/time.Duration(done+none), slow/time.Duration(done+none), work/(done+none))
	// Přání musí být vidět na výsledku
	a, b := s.snap(Pt{497475000, 133776000}, CAR, 500), s.snap(Pt{498000000, 127000000}, CAR, 3000)
	base, err := s.leg(a, b, CAR)
	must(err)
	o, _ := Params{url.Values{"exclude": {"motorway"}}}.routeOpts(CAR)
	no, err := s.legFor(a, b, CAR, o)
	must(err)
	if base.Mix["highway"]["motorway"] == 0 || no.Mix["highway"]["motorway"] != 0 || no.Sec <= base.Sec {
		t.Error("vyloučení dálnice", base.Mix["highway"], no.Mix["highway"])
	}
	short, _ := Params{url.Values{"type": {"shortest"}}}.routeOpts(CAR)
	if x, err := s.legFor(a, b, CAR, short); err != nil || x.M >= base.M {
		t.Error("nejkratší trasa není kratší", err)
	}
	for _, q := range []string{"avoid=nesmysl", "height=x", "speed=5", "bike=mtb", "avoid_areas=1,2", "type=x", "hills=99"} {
		v, _ := url.ParseQuery(q)
		if _, err := (Params{v}).routeOpts(CAR); err == nil {
			t.Errorf("neplatný parametr %s prošel", q)
		}
	}
}
