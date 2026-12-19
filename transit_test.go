package main

import (
	"archive/zip"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"
)

// Umělé jízdní řády: náhodné linky, přejezdy přes půlnoc, zákazy nástupu, výjimky v kalendáři i předjíždějící se spoje.
type fakeTrip struct {
	svc   int
	stops []int
	arr   []int
	dep   []int
	flag  []int
	typ   int
	wheel int
}

func fakeGTFS(t *testing.T, r *rand.Rand, path string, today time.Time, la0, lo0 float64) (trips []fakeTrip, pos []Pt, runs func(svc, day int) bool) {
	f, err := os.Create(path)
	must(err)
	z := zip.NewWriter(f)
	write := func(name, body string) {
		w, err := z.Create(name)
		must(err)
		w.Write([]byte(body))
	}
	const nStop, nSvc = 40, 7
	var b strings.Builder
	b.WriteString("stop_id,stop_name,stop_lat,stop_lon,location_type,parent_station,platform_code,wheelchair_boarding\n")
	for i := 0; i < nStop; i++ {
		la, lo := la0+r.Float64()*.06, lo0+r.Float64()*.09
		pos = append(pos, mkPt(la, lo))
		fmt.Fprintf(&b, "S%d,\"Zastávka, %d\",%.7f,%.7f,,,%d,\n", i, i, la, lo, i%3)
	}
	write("stops.txt", b.String())
	write("agency.txt", "agency_id,agency_name\nA,Dopravce\n")
	type ex struct{ s, d int }
	cal, exc := map[int]int{}, map[ex]bool{}
	b.Reset()
	b.WriteString("service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\n")
	for s := 0; s < nSvc; s++ {
		cal[s] = r.Intn(127) + 1
		row := []string{fmt.Sprint("V", s)}
		for d := 0; d < 7; d++ {
			row = append(row, fmt.Sprint(cal[s]>>d&1))
		}
		fmt.Fprintf(&b, "%s,%s,%s\n", strings.Join(row, ","), today.AddDate(0, 0, -10).Format("20060102"), today.AddDate(0, 0, 60).Format("20060102"))
	}
	write("calendar.txt", b.String())
	b.Reset()
	b.WriteString("service_id,date,exception_type\n")
	for k := 0; k < 12; k++ {
		s, d := r.Intn(nSvc), r.Intn(8)-2
		on := r.Intn(2) == 0
		if _, dup := exc[ex{s, d}]; dup {
			continue
		}
		exc[ex{s, d}] = on
		fmt.Fprintf(&b, "V%d,%s,%d\n", s, today.AddDate(0, 0, d).Format("20060102"), map[bool]int{true: 1, false: 2}[on])
	}
	write("calendar_dates.txt", b.String())
	var rt, tr, st strings.Builder
	rt.WriteString("route_id,agency_id,route_short_name,route_long_name,route_type\n")
	tr.WriteString("route_id,trip_id,service_id,trip_short_name,trip_headsign,wheelchair_accessible\n")
	st.WriteString("trip_id,arrival_time,departure_time,stop_id,stop_sequence,pickup_type,drop_off_type\n")
	hm := func(s int) string { return fmt.Sprintf("%02d:%02d:%02d", s/3600, s/60%60, s%60) }
	for l := 0; l < 30; l++ {
		n := 3 + r.Intn(7)
		stops := r.Perm(nStop)[:n]
		typ := []int{2, 3, 0, 11}[r.Intn(4)]
		fmt.Fprintf(&rt, "R%d,A,L%d,Linka %d,%d\n", l, l, l, typ)
		flags := make([]int, n)
		for i := 1; i < n-1; i++ {
			if r.Intn(8) == 0 {
				flags[i] = 1 + r.Intn(2)
			}
		}
		for k := 0; k < 6+r.Intn(10); k++ {
			x := fakeTrip{svc: r.Intn(nSvc), stops: stops, flag: flags, typ: typ, wheel: 1 + r.Intn(2)}
			c := (4 + r.Intn(22)) * 3600
			c += r.Intn(60) * 60
			for i := range stops {
				a := c
				c += r.Intn(3) * 60
				x.arr, x.dep = append(x.arr, a), append(x.dep, c)
				pu, do := 0, 0
				if flags[i] == 1 {
					pu = 1
				} else if flags[i] == 2 {
					do = 1
				}
				ta, td := hm(a), hm(c)
				fmt.Fprintf(&st, "T%d,%s,%s,S%d,%d,%d,%d\n", len(trips), ta, td, stops[i], i*5+1, pu, do)
				c += 120 + r.Intn(900)
			}
			fmt.Fprintf(&tr, "R%d,T%d,V%d,,Cíl %d,%d\n", l, len(trips), x.svc, stops[n-1], x.wheel)
			trips = append(trips, x)
		}
	}
	write("routes.txt", rt.String())
	write("trips.txt", tr.String())
	write("stop_times.txt", st.String())
	must(z.Close())
	must(f.Close())
	return trips, pos, func(s, d int) bool {
		if on, ok := exc[ex{s, d}]; ok {
			return on
		}
		return cal[s]>>((int(today.AddDate(0, 0, d).Weekday())+6)%7)&1 == 1
	}
}

// Pro zkoušku webu: GREEN_FAKE=cesta uloží umělé řády od dnešního dne.
func TestFakeTransit(t *testing.T) {
	out := os.Getenv("GREEN_FAKE")
	if out == "" {
		t.Skip("GREEN_FAKE není nastaveno")
	}
	n := time.Now().In(zonePrague)
	fakeGTFS(t, rand.New(rand.NewSource(4)), out+".zip", time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, zonePrague), 49.715, 13.335)
	must(importGTFS(out+".zip", out, n, "Sat, 19 Dec 2026 03:36:49 GMT"))
}

// Nezávislá kontrola: prosté zkoušení všech spojů všech dnů v každém kole, bez vzorů, řazení a půlení.
func TestTransit(t *testing.T) {
	r := rand.New(rand.NewSource(9))
	found, none, tight := 0, 0, 0
	for round := 0; round < 6; round++ {
		dir := t.TempDir()
		today := time.Date(2026, 12, 19, 0, 0, 0, 0, zonePrague).AddDate(0, 0, round)
		trips, pos, runs := fakeGTFS(t, r, dir+"/g.zip", today, 49.5, 13.3)
		must(importGTFS(dir+"/g.zip", dir+"/t.bin", today, "x"))
		tt, err := openTransit(dir + "/t.bin")
		must(err)
		if len(tt.trips) == 0 || len(tt.trips) > len(trips) || len(tt.pats) < 30 {
			t.Fatal("převod", len(tt.trips), len(trips), len(tt.pats))
		}
		ix := map[string]int{}
		for i := range tt.stops {
			ix[tt.s(tt.stops[i].Name)] = i
		}
		if ix["Zastávka, 7"] != 7 {
			t.Fatal("názvy zastávek")
		}
		day := 3 // základ je tři dny zpátky
		walk := func(a, b int) int {
			served := func(i int) bool { return tt.spAt[i] != tt.spAt[i+1] } // zastávka bez spojů k ničemu není
			if d := distM(pos[a], pos[b]); a != b && d <= 400 && served(a) && served(b) {
				return int(walkSec(d))
			}
			return 1 << 30
		}
		for c := 0; c < 120; c++ {
			dirn := int32(1 - 2*(c%2))
			a, b := r.Intn(len(pos)), r.Intn(len(pos))
			if a == b {
				continue
			}
			at := r.Intn(86400)
			o := &TOpt{modes: 127, rides: 4, change: 120, maxTime: 86400}
			if c%5 == 0 {
				o.wheel = true
			}
			if c%7 == 0 {
				o.modes = mTrain | mBus | mTrolley
			}
			acc := []tAccess{{uint32(a), int32(r.Intn(300))}}
			egr := []tAccess{{uint32(b), int32(r.Intn(300))}}
			// hrubá síla v otočitelném čase
			const big = 1 << 30
			src, dst, sacc, degr := a, b, int(acc[0].sec), int(egr[0].sec)
			if dirn == -1 {
				src, dst, sacc, degr = b, a, int(egr[0].sec), int(acc[0].sec)
			}
			lab := make([]int, len(pos))
			for i := range lab {
				lab[i] = big
			}
			lab[src] = at*int(dirn) + sacc
			best := make([]int, o.rides+1)
			bst := append([]int{}, lab...)
			best[0] = big
			for k := 1; k <= o.rides; k++ {
				ride := make([]int, len(pos))
				for i := range ride {
					ride[i] = big
				}
				sl := 0
				if k > 1 {
					sl = int(o.change)
				}
				for _, x := range trips {
					if o.wheel && x.wheel != 1 || o.modes>>modeOf(uint16(x.typ))&1 == 0 {
						continue
					}
					for d := -1; d <= 1; d++ {
						if !runs(x.svc, d) {
							continue
						}
						n := len(x.stops)
						for i := 0; i < n; i++ {
							for j := i + 1; j < n; j++ {
								if x.flag[i] == 1 || x.flag[j] == 2 {
									continue
								}
								dep, arr := x.dep[i]+d*86400, x.arr[j]+d*86400
								u, v, tu, tv := x.stops[i], x.stops[j], dep, arr
								if dirn == -1 {
									u, v, tu, tv = v, u, -arr, -dep
								}
								if lab[u] < big && lab[u]+sl <= tu && tv < ride[v] {
									ride[v] = tv
								}
							}
						}
					}
				}
				next := append([]int{}, ride...)
				for u := range pos {
					for v := range pos {
						if w := walk(u, v); ride[u] < big && w < big && ride[u]+w < next[v] {
							next[v] = ride[u] + w
						}
					}
				}
				for i := range next {
					if next[i] >= bst[i] || next[i] > at*int(dirn)+int(o.maxTime) {
						next[i] = big
					} else {
						bst[i] = next[i]
					}
				}
				lab = next
				best[k] = best[k-1]
				if lab[dst] < big && lab[dst]+degr < best[k] {
					best[k] = lab[dst] + degr
				}
			}
			q := tt.search(o.rides)
			goal := map[uint32]int32{uint32(dst): int32(degr)}
			fr := []tAccess{{uint32(src), int32(sacc)}}
			ends := tt.run(q, fr, goal, int32(at)*dirn, day, dirn, o)
			got := big
			for k := 1; k <= o.rides; k++ {
				if ends[k] >= 0 {
					got = int(q.l[k].t[ends[k]]) + degr
				}
				if got != best[k] {
					t.Fatalf("směr %d, %d→%d v %d, kolo %d: vyšlo %d, hrubě %d", dirn, a, b, at, k, got, best[k])
				}
			}
			tPool.Put(q)
			l := tt.plan(acc, egr, int32(at), day, dirn, o, 4)
			if best[o.rides] == big {
				none++
				if len(l) > 0 {
					t.Fatal("spojení, které nemá existovat")
				}
				continue
			}
			found++
			ok := false
			for _, j := range l {
				if dirn == 1 && int(j.arr) == best[o.rides] || dirn == -1 && -int(j.dep) == best[o.rides] {
					ok = true
				}
				if dirn == 1 && j.dep < int32(at) || dirn == -1 && j.arr > int32(at) || j.arr <= j.dep || len(j.rides) > o.rides {
					t.Fatal("spojení mimo zadaný čas", j, at)
				}
				for i, x := range j.rides { // každý přestup se musí dát stihnout a spoj v ten den jet
					p := &tt.pats[x.pat]
					if !tt.active(tt.trips[p.Trips+x.trip].Service, day+int(x.off)) || x.board >= x.down || tt.pflag[p.Stops+x.board]&1 != 0 || tt.pflag[p.Stops+x.down]&2 != 0 {
						t.Fatal("neplatná jízda")
					}
					if i > 0 {
						y := j.rides[i-1]
						w := tt.between(y.to, x.from)
						if w == tInf || tt.arrOf(y)+w+o.change > tt.depOf(x) {
							t.Fatalf("nestihnutelný přestup: příjezd %d, chůze %d, odjezd %d", tt.arrOf(y), w, tt.depOf(x))
						}
						tight++
					}
				}
				if tt.between(uint32(a), j.rides[0].from) == tInf || tt.between(j.rides[len(j.rides)-1].to, uint32(b)) == tInf {
					t.Fatal("spojení začíná nebo končí jinde")
				}
			}
			if !ok {
				t.Fatalf("nejlepší spojení chybí mezi výsledky: %v, čekám %d", l, best[o.rides])
			}
		}
	}
	if found < 200 || tight < 100 {
		t.Fatal("málo případů", found, tight)
	}
	t.Logf("%d hledání přesně, %d bez spojení, ověřeno %d přestupů", found, none, tight)
}
