package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func runJSON(t *testing.T, s *Store, src string) (out []map[string]any) {
	t.Helper()
	var b bytes.Buffer
	w := bufio.NewWriter(&b)
	_, err := s.runQL(src, 60*time.Second, 2000000, func(q *Query) (Writer, error) {
		if q.format == "geojson" {
			return &geoWriter{jsonWriter{w: w}}, nil
		}
		return &jsonWriter{w: w}, nil
	})
	if err != nil {
		t.Fatalf("%s\n%v", src, err)
	}
	w.Flush()
	if err := json.Unmarshal([]byte("["+b.String()+"]"), &out); err != nil {
		t.Fatalf("%s\nneplatný JSON: %v", src, err)
	}
	return
}
func tag(e map[string]any, k string) string { v, _ := e["tags"].(map[string]any)[k].(string); return v }

func TestQueryLanguage(t *testing.T) {
	src := os.Getenv("GREEN_DATA")
	if src == "" {
		t.Skip("GREEN_DATA není nastaveno")
	}
	s, err := openStore(src)
	must(err)
	box := "(49.73,13.35,49.76,13.40)"
	count := func(q string) string { return tag(runJSON(t, s, "[out:json];"+q+"out count;")[0], "total") }
	cafes := count(`nwr["amenity"="cafe"]` + box + ";")

	// make a souhrnné funkce
	r := runJSON(t, s, `[out:json];nwr["amenity"="cafe"]`+box+`;make stat pocet=count(nwr),"a:b"="x"+1,nej=max(id()),mini=min(id()),soucet=sum(1),prumer=avg(1),jeden=u(t["amenity"]),vse=set(t["amenity"]);out;`)
	if len(r) != 1 || r[0]["type"] != "stat" || tag(r[0], "pocet") != cafes || tag(r[0], "soucet") != cafes || tag(r[0], "a:b") != "x1" || tag(r[0], "prumer") != "1" || tag(r[0], "jeden") != "cafe" || tag(r[0], "vse") != "cafe" || tag(r[0], "nej") <= "0" {
		t.Error("make", r)
	}
	// convert: všechny prvky, kopie i mazání tagů, vlastní ID a geometrie
	r = runJSON(t, s, `[out:json];nwr["amenity"="cafe"]["name"]`+box+`;convert misto ::id=id(),::=::,!amenity,delka=strlen(t["name"]),typ=type(),::geom=center(geom());out geom;`)
	if len(r) == 0 {
		t.Fatal("convert nic nevrátil")
	}
	for _, e := range r {
		g, _ := e["geometry"].(map[string]any)
		if e["type"] != "misto" || tag(e, "amenity") != "" || tag(e, "name") == "" || tag(e, "delka") != fmt.Sprint(len([]rune(tag(e, "name")))) || g["type"] != "Point" {
			t.Fatal("convert", e)
		}
	}
	// for: skupiny musí dát dohromady celek
	r = runJSON(t, s, `[out:json];nwr["amenity"~"^(cafe|pub|bar)$"]`+box+`;for (t["amenity"]) {make druh jmeno=_.val,n=count(nwr);out;}`)
	if len(r) != 3 || tag(r[0], "jmeno") != "bar" || tag(r[1], "jmeno") != "cafe" || tag(r[1], "n") != cafes {
		t.Error("for", r)
	}
	if n := runJSON(t, s, `[out:json];node["amenity"="neexistuje"]`+box+`;for (t["x"]) {out;}out count;`); len(n) != 1 {
		t.Error("for nad prázdnou množinou", n)
	}
	// complete: souvislá síť ulic stejného jména jako ručně opakovaný dotaz
	seed := `way["highway"]["name"="Klatovská třída"]` + box + `;`
	full := tag(runJSON(t, s, "[out:json];"+seed+`complete(100){way["highway"="tertiary"](around:0);}out count;`)[0], "total")
	manual := seed
	for i := 0; i < 100; i++ {
		manual += `(._;way["highway"="tertiary"](around:0););`
	}
	if m := count(manual); m != full {
		t.Errorf("complete dal %s, ruční opakování %s", full, m)
	}
	// diff, adiff a compare proti záznamu změn
	day := `"2026-12-18T00:00:00Z"`
	for _, kind := range []string{"diff", "adiff"} {
		r = runJSON(t, s, `[out:json][`+kind+`:`+day+`];nwr["highway"];out meta geom;`)
		want := map[string]bool{}
		past, err := s.past(1797552000)
		must(err)
		for k, old := range past {
			now := s.Get(uint8(k>>62), int64(k<<2>>28))
			has := func(o *Obj) bool { return o != nil && len(o.Tags) > 0 && o.Get("highway") != "" }
			if has(old) && !has(now) {
				want[fmt.Sprint("delete", k)] = true
			} else if !has(old) && has(now) {
				want[fmt.Sprint("create", k)] = true
			} else if has(old) && (old.Ver != now.Ver || kind == "adiff" && string(objOut(old)) != string(objOut(now))) {
				want[fmt.Sprint("modify", k)] = true
			}
		}
		got := map[string]bool{}
		for _, e := range r {
			x, _ := e["new"].(map[string]any)
			if x == nil {
				x = e["old"].(map[string]any)
			}
			ty := uint8(strings.Index("node way  relation", x["type"].(string)) / 5)
			got[fmt.Sprint(e["action"], okey(ty, int64(x["id"].(float64))))] = true
		}
		if len(want) < 20 {
			t.Fatal("málo změn, test by nic neověřil")
		}
		for k := range want {
			if !got[k] {
				t.Errorf("%s: chybí %s", kind, k)
			}
		}
		for k := range got {
			if !want[k] {
				t.Errorf("%s: navíc %s", kind, k)
			}
		}
		t.Logf("%s: %d změn souhlasí", kind, len(got))
	}
	r = runJSON(t, s, `[out:json][diff:`+day+`];nwr["highway"];compare(delta:t["surface"]);out tags;`)
	for _, e := range r {
		a, _ := e["old"].(map[string]any)
		b, _ := e["new"].(map[string]any)
		if a != nil && b != nil && tag(a, "surface") == tag(b, "surface") {
			t.Error("compare nechal prvek beze změny povrchu", e)
		}
	}
	t.Logf("compare: povrch se změnil u %d cest", len(r))
	// autoři: filtr musí dát totéž jako ruční výběr z out meta
	dir := t.TempDir()
	importUsers("data/plzensky.osm.pbf", dir, 0)
	s.users.Store(openUsers(dir))
	all, per := runJSON(t, s, `[out:json];nwr["amenity"]`+box+`;out meta;`), map[string]int{}
	none := 0
	for _, e := range all {
		if u, _ := e["user"].(string); u != "" {
			per[u]++
		} else {
			none++
		}
	}
	top, n := "", 0
	for u, c := range per {
		if c > n {
			top, n = u, c
		}
	}
	q, _ := json.Marshal(top)
	if c := count(`nwr["amenity"](user:` + string(q) + `)` + box + `;`); c != fmt.Sprint(n) {
		t.Errorf("filtr autora dal %s, ručně %d", c, n)
	}
	if c := count(fmt.Sprintf(`nwr["amenity"](uid:%d)%s;`, s.uid(top), box)); c != fmt.Sprint(n) {
		t.Errorf("filtr uid dal %s, ručně %d", c, n)
	}
	if none > len(all)/50 {
		t.Errorf("bez autora je %d z %d", none, len(all))
	}
	t0 := time.Now()
	c := count(`nwr(user:` + string(q) + `);`)
	t.Logf("autor s %d místy, celkem %s objektů za %v, bez jména %d z %d", n, c, time.Since(t0), none, len(all))
	for _, bad := range []string{`make;`, `convert x a;`, `for (t["x"]`, `complete{`, `compare();`, `node(user:);`, `make x a=`} {
		if _, err := s.runQL("[out:json];"+bad, time.Second, 1000, func(q *Query) (Writer, error) { return &jsonWriter{w: bufio.NewWriter(devnull{})}, nil }); err == nil {
			t.Errorf("chybný dotaz %q prošel", bad)
		}
	}
}
