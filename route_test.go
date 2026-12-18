package main

import (
	"math/rand"
	"os"
	"slices"
	"testing"
	"time"
)

// flat je obyčejný Dijkstra po všech hranách, tedy nezávislá kontrola zrychleného hledání.
func flat(n *Net, p int, a, b []seed) uint32 {
	q := newSearch(n, p)
	defer pool.Put(q)
	q.start(0, a)
	best := uint32(inf)
	for {
		v, d, ok := q.step(0, true)
		if !ok || d >= best {
			return best
		}
		for _, s := range b {
			if s.v == v && d+s.cost < best {
				best = d + s.cost
			}
		}
	}
}
func openTest(t testing.TB) *Store {
	dir := os.Getenv("GREEN_DATA")
	if dir == "" {
		t.Skip("GREEN_DATA není nastaveno")
	}
	s, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.graph = buildGraph(s)
	return s
}
func compare(t *testing.T, s *Store, count int, r *rand.Rand) {
	n := s.graph.net.Load()
	var all []Pt
	for _, l := range n.leaves {
		for i := 0; i < len(l.pts); i += 37 {
			all = append(all, l.pts[i])
		}
	}
	var fast, slow time.Duration
	work, ok := 0, 0
	for i := 0; i < count; i++ {
		p := i % 3
		a, b := s.snap(all[r.Intn(len(all))], p, 500), s.snap(all[r.Intn(len(all))], p, 500)
		if a == nil || b == nil {
			continue
		}
		x, y := n.seeds(a, p, 0), n.seeds(b, p, 1)
		t0 := time.Now()
		q := newSearch(n, p)
		d, hops, first, last := q.route(x, y)
		work += q.Work
		pool.Put(q)
		fast += time.Since(t0)
		t0 = time.Now()
		want := flat(n, p, x, y)
		slow += time.Since(t0)
		if d != want {
			t.Fatalf("%s: zrychlené %d, obyčejné %d", profName[p], d, want)
		}
		if m := n.many(p, 0, x, [][]seed{y}); m[0] != want {
			t.Fatalf("matice %d, obyčejné %d", m[0], want)
		}
		if m := n.many(p, 1, y, [][]seed{x}); m[0] != want {
			t.Fatalf("zpětná matice %d, obyčejné %d", m[0], want)
		}
		if d == inf {
			continue
		}
		ok++
		sum := func(ss []seed, v uint32) uint32 {
			c := uint32(inf)
			for _, s := range ss {
				if s.v == v {
					c = min(c, s.cost)
				}
			}
			return c
		}
		total, at := sum(x, first), first
		for _, h := range hops {
			if h.from != at {
				t.Fatal("rozbalená trasa není souvislá")
			}
			total += cost(&h.e, p, 0)
			at = h.to
		}
		if at != last || total+sum(y, last) != d {
			t.Fatalf("rozbalená trasa má %d, hledání %d", total+sum(y, last), d)
		}
	}
	t.Logf("%d tras shodných, zrychlené %v, obyčejné %v, uzavřených vrcholů průměrně %d", ok, fast/time.Duration(count), slow/time.Duration(count), work/count)
}
func TestRoutes(t *testing.T) {
	s := openTest(t)
	r := rand.New(rand.NewSource(1))
	compare(t, s, 400, r)
	// Smazání a změna silnic: průběžná oprava se musí shodovat s grafem postaveným od nuly.
	var roads []*Obj
	roadsIn(s, &Box{497000000, 133000000, 498000000, 134500000}, func(o *Obj, _, _ Speeds) { roads = append(roads, o) })
	var cs []Change
	for i := 0; i < 300; i++ {
		o := roads[r.Intn(len(roads))]
		if slices.ContainsFunc(cs, func(c Change) bool { return c.Key == o.Key() }) {
			continue
		}
		var n *Obj
		if i%2 == 0 {
			c := *o
			c.Ver++
			c.Tags = append(slices.Clone(o.Tags), Tag{"oneway", "yes"}, Tag{"maxspeed", "20"})
			n = &c
		}
		cs = append(cs, Change{o.Key(), 2, o, n})
	}
	for _, c := range cs {
		s.install(c.Key, c.New, false)
	}
	t0 := time.Now()
	s.graph.update(s, cs)
	t.Logf("oprava po %d změnách: %v", len(cs), time.Since(t0))
	old := s.graph.net.Load()
	fresh := &Net{axis: old.axis, cut: old.cut, depth: old.depth, rects: old.rects, leaves: make([]*Leaf, len(old.leaves))}
	par(len(fresh.leaves), func(i int) { fresh.leaves[i] = fresh.buildLeaf(s, i) })
	for k := range fresh.leaves {
		fresh.link(k)
	}
	for k := range fresh.leaves {
		if !slices.Equal(fresh.leaves[k].ids, old.leaves[k].ids) || len(fresh.leaves[k].edges) != len(old.leaves[k].edges) {
			t.Fatalf("buňka %d se po opravě liší", k)
		}
	}
	compare(t, s, 200, r)
	t0 = time.Now()
	s.graph.update(s, cs[:1])
	t.Logf("oprava po jedné změně: %v", time.Since(t0))
}
