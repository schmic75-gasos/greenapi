package main

import (
	"math/rand"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOpeningHours(t *testing.T) {
	at := func(s string) time.Time {
		x, err := time.ParseInLocation("2006-01-02 15:04", s, zonePrague)
		must(err)
		return x
	}
	for _, c := range []struct {
		oh, at   string
		open, ok bool
	}{
		{"Mo-Fr 08:00-18:00", "2026-12-18 17:59", true, true}, {"Mo-Fr 08:00-18:00", "2026-12-18 18:00", false, true}, {"Mo-Fr 08:00-18:00", "2026-12-19 10:00", false, true},
		{"24/7", "2026-12-19 03:00", true, true}, {"Fr,Sa 20:00-02:00", "2026-12-20 01:30", true, true}, {"Fr,Sa 20:00-02:00", "2026-12-21 01:30", false, true},
		{"Mo-Su 10:00-22:00; PH off", "2026-12-24 11:00", false, true}, {"Mo-Su 10:00-22:00; PH off", "2026-12-23 11:00", true, true},
		{"Mo-Fr 08:00-12:00,13:00-17:00", "2026-12-18 12:30", false, true}, {"Apr-Oct: Mo-Su 09:00-17:00", "2026-12-18 12:00", false, true}, {"Apr-Oct: Mo-Su 09:00-17:00", "2026-07-18 12:00", true, true},
		{"sunrise-sunset", "2026-12-18 12:00", false, false}, {"Mo[1] 08:00-10:00", "2026-12-07 09:00", false, false}, {"", "2026-12-18 12:00", false, false},
		{"Mo-Su 10:00-20:00; PH off", "2026-04-06 12:00", false, true}, // Velikonoční pondělí
	} {
		if o, ok := openAt(c.oh, at(c.at)); o != c.open || ok != c.ok {
			t.Errorf("%q %s: otevřeno=%v srozumitelné=%v", c.oh, c.at, o, ok)
		}
	}
}
func TestEncode(t *testing.T) {
	d := &Dict{Keys: []string{"highway"}, Vals: []string{"residential", "outer"}}
	d.index()
	for _, o := range []*Obj{
		{T: NODE, ID: 14325605883, Ver: 3, TS: 1797616214, CS: 193476337, Pt: Pt{-497475000, 133776000}, Tags: []Tag{{"name", "Plzeň"}, {"highway", "residential"}}},
		{T: WAY, ID: 5, Refs: []int64{9, 3, 14325605883, 9}, Pts: []Pt{{1, 2}, {noCoord, 0}, {-50, 70}, {1, 2}}, Tags: []Tag{{"highway", ""}}},
		{T: REL, ID: 7, Mem: []Member{{WAY, 5, "outer"}, {NODE, 2, "x"}}, Box: Box{1, 2, 3, 4}}} {
		if o.T != REL {
			o.fixBox()
		}
		for _, x := range []*Dict{noDict, d} {
			if got := decode(o.encode(nil, x), x); !reflect.DeepEqual(got, o) {
				t.Errorf("zápis a čtení se liší:\n%+v\n%+v", got, o)
			}
		}
	}
}
func TestSeq(t *testing.T) {
	r, dir := rand.New(rand.NewSource(2)), t.TempDir()
	srt := newU64Sorter(dir, "x", 8000)
	var all []uint64
	for i := 0; i < 50000; i++ {
		v := uint64(r.Intn(40))<<26 | uint64(r.Intn(1<<20))
		all = append(all, v)
		srt.Add(v)
	}
	w, _ := newSeqWriter(dir + "/s")
	srt.Each(w.Add)
	must(w.Close())
	slices.Sort(all)
	all = slices.Compact(all)
	s, err := openSeq(dir + "/s")
	must(err)
	if s.N != len(all) {
		t.Fatal(s.N, len(all))
	}
	for k := 0; k < 300; k++ {
		c, v := s.cursor(), uint64(0)
		for v += uint64(r.Intn(1 << 28)); ; v += uint64(r.Intn(1 << 29)) {
			i, _ := slices.BinarySearch(all, v)
			if ok := c.seek(v); ok != (i < len(all)) || ok && c.cur != all[i] {
				t.Fatal("seek vrátil jinou hodnotu")
			} else if !ok {
				break
			}
		}
	}
}
func TestGeometry(t *testing.T) {
	sq := []Pt{{0, 0}, {0, 1000}, {1000, 1000}, {1000, 0}, {0, 0}}
	if ringArea(sq) <= 0 {
		t.Error("prstenec proti směru hodin má mít kladnou plochu")
	}
	hole := []Pt{{400, 400}, {400, 600}, {600, 600}, {600, 400}, {400, 400}}
	p := newPoly([][]Pt{sq, hole})
	if !p.has(Pt{100, 100}) || p.has(Pt{500, 500}) || p.has(Pt{1500, 500}) || !p.hitLine([]Pt{{500, -500}, {500, 1500}}) || p.hitLine([]Pt{{2000, 0}, {2000, 500}}) {
		t.Error("bod nebo čára v ploše")
	}
	island := []Pt{{450, 450}, {450, 550}, {550, 550}, {550, 450}, {450, 450}}
	if a := ringsArea([][]Pt{hole, island, sq}); a != 1000*1000-200*200+100*100 {
		t.Error("plocha s dírou a ostrovem v díře", a)
	}
	if r := rings([][]Pt{{{0, 0}, {0, 9}}, {{5, 5}, {0, 0}}, {{0, 9}, {5, 5}}}); len(r) != 1 || len(r[0]) != 4 || r[0][0] != r[0][3] {
		t.Error("skládání prstence", r)
	}
}
func TestText(t *testing.T) {
	for _, c := range []struct {
		a, b string
		d    int
	}{{"republiky", "republiki", 1}, {"plzen", "plezn", 1}, {"praha", "brno", 99}, {"ab", "ab", 0}} {
		if d := editDist(c.a, c.b, 2); d != c.d {
			t.Error(c.a, c.b, d)
		}
	}
	if n := norm("Příliš ŽLUŤOUČKÝ kůň č. 12/3a"); n != "prilis zlutoucky kun c 12 3a" {
		t.Error(n)
	}
	if q := query("points=1,2;3,4&x=a%3Bb"); q.Get("points") != "1,2;3,4" || q.Get("x") != "a;b" {
		t.Error("středník v adrese", q)
	}
	if l := literals("^(cafe|pub)$"); !slices.Equal(l, []string{"cafe", "pub"}) || literals("^(a.c)$") != nil || literals("cafe") != nil {
		t.Error("rozklad výrazu", l)
	}
}

func TestAssets(t *testing.T) {
	for _, p := range []string{"index.html", "analyzy.html", "tagy.html", "docs.html"} {
		b := string(assetVersions(p))
		if regexp.MustCompile(`"/assets/[a-z.]+\.(js|css)"`).MatchString(b) || !strings.Contains(b, "app.css?v="+assetHash("app.css")) {
			t.Errorf("%s odkazuje na soubor bez otisku, prohlížeč by mohl použít starý", p)
		}
	}
}
