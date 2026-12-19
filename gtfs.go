package main

import (
	"archive/zip"
	"bufio"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---- Jízdní řády. Spoje se stejnou posloupností zastávek tvoří vzor, v něm jsou seřazené tak, že se nikde
// nepředjíždějí. Vše leží v jednom souboru mapovaném z disku, takže v paměti zůstává jen to, co se hledá.
const gtfsURL = "https://www.spojenka.cz/jrdata/jizdnirady-gtfs.zip"
const tWords = 6 // 384 dnů platnosti na bitech

type TStop struct {
	P              Pt
	Name, Platform uint32
	Parent         int32 // -1 = sama je stanicí
	Wheel          uint32
}
type TRoute struct {
	Short, Long, Agency uint32
	Type                uint16
	Night, Sub          uint8
}
type TPat struct{ Route, Stops, Trips, Times, NStop, NTrip uint32 }
type TTrip struct{ Service, Head, Short, Wheel uint32 }
type TTime struct{ Arr, Dep uint32 }
type TLink struct{ A, B uint32 }
type Transit struct {
	Base     string // první den bitové mapy
	Built    int64
	Modified string
	base     time.Time
	stops    []TStop
	routes   []TRoute
	pats     []TPat
	trips    []TTrip
	times    []TTime
	pstop    []uint32
	pflag    []uint8 // 1 = nelze nastoupit, 2 = nelze vystoupit
	days     []uint64
	sp       []TLink // zastávka → (vzor, pořadí)
	spAt     []uint32
	walk     []TLink // zastávka → (zastávka, sekundy)
	walkAt   []uint32
	kids     map[uint32][]uint32
	str      []byte
}
type transitHead struct {
	Version        int
	Base, Modified string
	Built          int64
	Pos            map[string][2]uint64
}

func (t *Transit) s(i uint32) string {
	d := dec{b: t.str, p: int(i)}
	n := int(d.u())
	return string(t.str[d.p : d.p+n])
}

type strTab struct {
	b []byte
	m map[string]uint32
}

func (s *strTab) add(v string) uint32 {
	if i, ok := s.m[v]; ok {
		return i
	}
	i := uint32(len(s.b))
	e := enc{s.b}
	e.u(uint64(len(v)))
	s.b = append(e.b, v...)
	s.m[strings.Clone(v)] = i
	return i
}

const transitVersion = 3

// eachCSV čte soubor z archivu podle názvů sloupců. Chybějící sloupec vrací prázdný text.
func eachCSV(z *zip.Reader, name string, cols []string, fn func([]string)) error {
	f, err := z.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	r := csv.NewReader(bufio.NewReaderSize(f, 1<<20))
	r.ReuseRecord, r.LazyQuotes, r.FieldsPerRecord = true, true, -1
	h, err := r.Read()
	if err != nil {
		return err
	}
	at := make([]int, len(cols))
	for i, c := range cols {
		at[i] = -1
		for j, x := range h {
			if strings.TrimPrefix(x, "\ufeff") == c {
				at[i] = j
			}
		}
	}
	out := make([]string, len(cols))
	for {
		x, err := r.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		for i, j := range at {
			out[i] = ""
			if j >= 0 && j < len(x) {
				out[i] = x[j]
			}
		}
		fn(out)
	}
}
func hms(s string) (uint32, bool) {
	s = strings.TrimSpace(s)
	a := strings.Split(s, ":")
	if len(a) != 3 {
		return 0, false
	}
	var v [3]int
	for i := range a {
		n, err := strconv.Atoi(a[i])
		if err != nil || n < 0 {
			return 0, false
		}
		v[i] = n
	}
	return uint32(v[0]*3600 + v[1]*60 + v[2]), true
}

func importGTFS(path, out string, today time.Time, modified string) error {
	t0 := time.Now()
	zf, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer zf.Close()
	z := &zf.Reader
	st := &strTab{m: map[string]uint32{}}
	st.add("")
	t := &Transit{Built: time.Now().Unix(), Modified: modified}
	t.base = time.Date(today.Year(), today.Month(), today.Day()-3, 0, 0, 0, 0, zonePrague)
	t.Base = t.base.Format("20060102")
	dayOf := func(s string) int {
		d, err := time.ParseInLocation("20060102", s, zonePrague)
		if err != nil {
			return -1 << 30
		}
		return int(math.Round(d.Sub(t.base).Hours() / 24))
	}
	svc := map[string]uint32{}
	service := func(id string) uint32 {
		i, ok := svc[id]
		if !ok {
			i = uint32(len(svc))
			svc[strings.Clone(id)] = i
			t.days = append(t.days, make([]uint64, tWords)...)
		}
		return i
	}
	bit := func(s uint32, d int, on bool) {
		if d < 0 || d >= tWords*64 {
			return
		}
		w, b := int(s)*tWords+d/64, uint64(1)<<(d%64)
		if on {
			t.days[w] |= b
		} else {
			t.days[w] &^= b
		}
	}
	missing := func(err error) error {
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	wd := []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}
	e1 := missing(eachCSV(z, "calendar.txt", append([]string{"service_id", "start_date", "end_date"}, wd...), func(r []string) {
		s, a, b := service(r[0]), dayOf(r[1]), dayOf(r[2])
		for d := max(a, 0); d <= min(b, tWords*64-1); d++ {
			if r[3+(int(t.base.AddDate(0, 0, d).Weekday())+6)%7] == "1" {
				bit(s, d, true)
			}
		}
	}))
	e2 := missing(eachCSV(z, "calendar_dates.txt", []string{"service_id", "date", "exception_type"}, func(r []string) { bit(service(r[0]), dayOf(r[1]), r[2] == "1") }))
	stopIx, parents := map[string]uint32{}, map[int]string{}
	e3 := eachCSV(z, "stops.txt", []string{"stop_id", "stop_name", "stop_lat", "stop_lon", "location_type", "parent_station", "platform_code", "wheelchair_boarding"}, func(r []string) {
		la, a := strconv.ParseFloat(strings.TrimSpace(r[2]), 64)
		lo, b := strconv.ParseFloat(strings.TrimSpace(r[3]), 64)
		if a != nil || b != nil || la < 30 || la > 72 || r[4] != "" && r[4] != "0" && r[4] != "1" {
			return
		}
		w, _ := strconv.Atoi(r[7])
		if r[5] != "" {
			parents[len(t.stops)] = strings.Clone(r[5])
		}
		stopIx[strings.Clone(r[0])] = uint32(len(t.stops))
		t.stops = append(t.stops, TStop{mkPt(la, lo), st.add(r[1]), st.add(r[6]), -1, uint32(w)})
	})
	for i, p := range parents {
		if j, ok := stopIx[p]; ok {
			t.stops[i].Parent = int32(j)
		}
	}
	agency := map[string]uint32{}
	e4 := eachCSV(z, "agency.txt", []string{"agency_id", "agency_name"}, func(r []string) { agency[strings.Clone(r[0])] = st.add(r[1]) })
	routeIx := map[string]uint32{}
	e5 := eachCSV(z, "routes.txt", []string{"route_id", "agency_id", "route_short_name", "route_long_name", "route_type", "is_night", "is_substitute_transport"}, func(r []string) {
		ty, _ := strconv.Atoi(r[4])
		routeIx[strings.Clone(r[0])] = uint32(len(t.routes))
		x := TRoute{st.add(r[2]), st.add(r[3]), agency[r[1]], uint16(ty), 0, 0}
		if r[5] == "1" {
			x.Night = 1
		}
		if r[6] == "1" {
			x.Sub = 1
		}
		t.routes = append(t.routes, x)
	})
	type trip struct {
		TTrip
		route uint32
	}
	var trips []trip
	tripIx := map[string]uint32{}
	e6 := eachCSV(z, "trips.txt", []string{"trip_id", "route_id", "service_id", "trip_short_name", "trip_headsign", "wheelchair_accessible"}, func(r []string) {
		ri, a := routeIx[r[1]]
		s, b := svc[r[2]]
		if !a || !b || !slices.ContainsFunc(t.days[int(s)*tWords:int(s+1)*tWords], func(x uint64) bool { return x != 0 }) {
			return
		}
		w, _ := strconv.Atoi(r[5])
		tripIx[strings.Clone(r[0])] = uint32(len(trips))
		trips = append(trips, trip{TTrip{s, st.add(r[4]), st.add(r[3]), uint32(w)}, ri})
	})
	type row struct {
		trip, stop, arr, dep uint32
		seq                  uint16
		flag                 uint8
	}
	const none = math.MaxUint32
	var rows []row
	e7 := eachCSV(z, "stop_times.txt", []string{"trip_id", "stop_id", "arrival_time", "departure_time", "stop_sequence", "pickup_type", "drop_off_type"}, func(r []string) {
		ti, a := tripIx[r[0]]
		si, b := stopIx[r[1]]
		if !a || !b {
			return
		}
		x := row{trip: ti, stop: si, arr: none, dep: none}
		if v, ok := hms(r[2]); ok {
			x.arr, x.dep = v, v
		}
		if v, ok := hms(r[3]); ok {
			x.dep = v
			if x.arr == none {
				x.arr = v
			}
		}
		n, _ := strconv.Atoi(r[4])
		x.seq = uint16(n)
		if r[5] == "1" {
			x.flag |= 1
		}
		if r[6] == "1" {
			x.flag |= 2
		}
		rows = append(rows, x)
	})
	for _, e := range []error{e1, e2, e3, e4, e5, e6, e7} {
		if e != nil {
			return e
		}
	}
	slices.SortStableFunc(rows, func(a, b row) int {
		if a.trip != b.trip {
			return int(int64(a.trip) - int64(b.trip))
		}
		return int(a.seq) - int(b.seq)
	})
	groups, keys := map[string][][2]int{}, []string{}
	var kb []byte
	for i := 0; i < len(rows); {
		j := i
		for j < len(rows) && rows[j].trip == rows[i].trip {
			j++
		}
		l := rows[i:j]
		good := len(l) > 1 && l[0].dep != none && l[len(l)-1].arr != none
		for a := 0; good && a < len(l); a++ { // chybějící časy rovnoměrně mezi známé
			if l[a].arr != none {
				continue
			}
			b := a
			for l[b].arr == none {
				b++
			}
			from, to := l[a-1].dep, l[b].arr
			for c := a; c < b; c++ {
				v := from + (to-from)*uint32(c-a+1)/uint32(b-a+1)
				l[c].arr, l[c].dep = v, v
			}
		}
		for a := range l {
			if good && (l[a].dep < l[a].arr || a > 0 && l[a].arr < l[a-1].dep) {
				good = false // čas běží pozpátku, spoj je vadný
			}
		}
		if good {
			e := enc{kb[:0]}
			e.u(uint64(trips[l[0].trip].route))
			for _, x := range l {
				e.u(uint64(x.stop))
				e.b = append(e.b, x.flag)
			}
			kb = e.b
			if _, ok := groups[string(kb)]; !ok {
				keys = append(keys, string(kb))
			}
			groups[string(kb)] = append(groups[string(kb)], [2]int{i, j})
		}
		i = j
	}
	sort.Strings(keys)
	for _, k := range keys {
		g := groups[k]
		slices.SortStableFunc(g, func(a, b [2]int) int { return int(int64(rows[a[0]].dep) - int64(rows[b[0]].dep)) })
		n := g[0][1] - g[0][0]
		var chains [][][2]int
	next:
		for _, x := range g {
			for c := range chains {
				last, ok := chains[c][len(chains[c])-1], true
				for q := 0; q < n && ok; q++ {
					ok = rows[last[0]+q].arr <= rows[x[0]+q].arr && rows[last[0]+q].dep <= rows[x[0]+q].dep
				}
				if ok {
					chains[c] = append(chains[c], x)
					continue next
				}
			}
			chains = append(chains, [][2]int{x})
		}
		for _, c := range chains {
			p := TPat{trips[rows[g[0][0]].trip].route, uint32(len(t.pstop)), uint32(len(t.trips)), uint32(len(t.times)), uint32(n), uint32(len(c))}
			for q := 0; q < n; q++ {
				t.pstop, t.pflag = append(t.pstop, rows[g[0][0]+q].stop), append(t.pflag, rows[g[0][0]+q].flag)
			}
			for _, x := range c {
				t.trips = append(t.trips, trips[rows[x[0]].trip].TTrip)
				for q := x[0]; q < x[1]; q++ {
					t.times = append(t.times, TTime{rows[q].arr, rows[q].dep})
				}
			}
			t.pats = append(t.pats, p)
		}
	}
	nr := len(rows)
	rows, groups = nil, nil
	t.index()
	t.str = st.b
	if err = t.save(out); err != nil {
		return err
	}
	log.Printf("jízdní řády: %d zastávek, %d linek, %d spojů, %d vzorů, %d z %d časů za %s", len(t.stops), len(t.routes), len(t.trips), len(t.pats), len(t.times), nr, time.Since(t0).Round(time.Second))
	return nil
}

// index doplní zpětné odkazy ze zastávek a pěší přestupy.
func (t *Transit) index() {
	n := len(t.stops)
	csr := func(l [][]TLink) (a []TLink, at []uint32) {
		for _, x := range l {
			at, a = append(at, uint32(len(a))), append(a, x...)
		}
		return a, append(at, uint32(len(a)))
	}
	l := make([][]TLink, n)
	for p := range t.pats {
		x := &t.pats[p]
		for i := uint32(0); i < x.NStop; i++ {
			s := t.pstop[x.Stops+i]
			l[s] = append(l[s], TLink{uint32(p), i})
		}
	}
	t.sp, t.spAt = csr(l)
	const cell, radius = 40000, 400.0
	grid := map[[2]int32][]uint32{}
	for i := range t.stops {
		if len(l[i]) > 0 {
			p := t.stops[i].P
			k := [2]int32{floorDiv(p.Lat, cell), floorDiv(p.Lon, cell)}
			grid[k] = append(grid[k], uint32(i))
		}
	}
	w := make([][]TLink, n)
	for i := range t.stops {
		if len(l[i]) == 0 {
			continue
		}
		a := &t.stops[i]
		b := boxAround(Box{a.P.Lat, a.P.Lon, a.P.Lat, a.P.Lon}, radius)
		cellsOf(b, cell, func(c [2]int32) {
			for _, j := range grid[c] {
				if d := distM(a.P, t.stops[j].P); int(j) != i && d <= radius {
					w[i] = append(w[i], TLink{j, walkSec(d)})
				}
			}
		})
	}
	t.walk, t.walkAt = csr(w)
}

// walkSec: chůze mezi blízkými zastávkami, vzdušná vzdálenost s přirážkou za skutečnou cestu.
func walkSec(m float64) uint32 { return uint32(30 + m*1.35/1.25) }

func (t *Transit) save(path string) error {
	f, err := os.Create(path + ".new")
	if err != nil {
		return err
	}
	defer f.Close()
	o := &outFile{w: bufio.NewWriterSize(f, 1<<20)}
	o.put(make([]byte, headSize))
	h := transitHead{Version: transitVersion, Base: t.Base, Modified: t.Modified, Built: t.Built, Pos: map[string][2]uint64{}}
	put := func(n string, l int, b []byte) { h.Pos[n] = [2]uint64{o.put(b), uint64(l)} }
	put("stops", len(t.stops), sliceBytes(t.stops))
	put("routes", len(t.routes), sliceBytes(t.routes))
	put("pats", len(t.pats), sliceBytes(t.pats))
	put("trips", len(t.trips), sliceBytes(t.trips))
	put("times", len(t.times), sliceBytes(t.times))
	put("pstop", len(t.pstop), sliceBytes(t.pstop))
	put("pflag", len(t.pflag), t.pflag)
	put("days", len(t.days), sliceBytes(t.days))
	put("sp", len(t.sp), sliceBytes(t.sp))
	put("spAt", len(t.spAt), sliceBytes(t.spAt))
	put("walk", len(t.walk), sliceBytes(t.walk))
	put("walkAt", len(t.walkAt), sliceBytes(t.walkAt))
	put("str", len(t.str), t.str)
	if err = o.w.Flush(); err != nil {
		return err
	}
	b, _ := json.Marshal(h)
	if _, err = f.WriteAt(b, 0); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}
func openTransit(path string) (*Transit, error) {
	b, err := mmap(path)
	if err != nil {
		return nil, err
	}
	var h transitHead
	if len(b) < headSize {
		return nil, errors.New("soubor jízdních řádů je neúplný")
	}
	if err = json.NewDecoder(io.NewSectionReader(bytesAt(b[:headSize]), 0, headSize)).Decode(&h); err != nil {
		return nil, err
	}
	if h.Version != transitVersion {
		return nil, errors.New("jízdní řády jsou z jiné verze programu")
	}
	t := &Transit{Base: h.Base, Built: h.Built, Modified: h.Modified, kids: map[uint32][]uint32{}}
	if t.base, err = time.ParseInLocation("20060102", h.Base, zonePrague); err != nil {
		return nil, err
	}
	at := func(n string) (*reader8, int) { return &reader8{b, h.Pos[n][0]}, int(h.Pos[n][1]) }
	t.stops, t.routes, t.pats, t.trips = take[TStop](at("stops")), take[TRoute](at("routes")), take[TPat](at("pats")), take[TTrip](at("trips"))
	t.times, t.pstop, t.pflag, t.days = take[TTime](at("times")), take[uint32](at("pstop")), take[uint8](at("pflag")), take[uint64](at("days"))
	t.sp, t.spAt, t.walk, t.walkAt, t.str = take[TLink](at("sp")), take[uint32](at("spAt")), take[TLink](at("walk")), take[uint32](at("walkAt")), take[byte](at("str"))
	for i := range t.stops {
		g := t.group(uint32(i))
		t.kids[g] = append(t.kids[g], uint32(i))
	}
	return t, nil
}
func (t *Transit) group(i uint32) uint32 {
	if p := t.stops[i].Parent; p >= 0 {
		return uint32(p)
	}
	return i
}

// keepTransit udržuje řády čerstvé. Zdroj se aktualizuje v 4:30 a prosí o náhodný čas mezi 4:40 a 5:00
// a o stahování jen při změně.
func (s *Store) keepTransit() {
	path := s.dir + "/transit.bin"
	t, err := openTransit(path)
	if err == nil {
		s.transit.Store(t)
		log.Printf("jízdní řády načtené: %d zastávek, %d spojů", len(t.stops), len(t.trips))
	}
	if os.Getenv("GTFS") == "0" {
		return
	}
	get := func() {
		if s.paused.Load() {
			return
		}
		mod := ""
		if t := s.transit.Load(); t != nil {
			mod = t.Modified
		}
		done, err := fetchGTFS(s.dir, mod)
		if err != nil {
			log.Printf("jízdní řády: %v", err)
			return
		}
		if !done {
			return
		}
		if t, err := openTransit(path); err != nil {
			log.Printf("jízdní řády: %v", err)
		} else {
			s.transit.Store(t)
		}
	}
	if t == nil {
		get()
	}
	for {
		n := time.Now().In(zonePrague)
		next := time.Date(n.Year(), n.Month(), n.Day(), 4, 40, rand.Intn(1200), 0, zonePrague)
		if !next.After(n) {
			next = next.AddDate(0, 0, 1)
		}
		time.Sleep(time.Until(next))
		get()
		if s.transit.Load() == nil {
			time.Sleep(time.Hour)
		}
	}
}

// fetchGTFS stáhne archiv a převede ho v samostatném procesu, aby paměť potřebná k převodu nezůstala serveru.
func fetchGTFS(dir, modified string) (bool, error) {
	rq, _ := http.NewRequest("GET", env("GTFS_URL", gtfsURL), nil)
	rq.Header.Set("User-Agent", "osm-data-client/1.0")
	if modified != "" {
		rq.Header.Set("If-Modified-Since", modified)
	}
	c := http.Client{Timeout: 15 * time.Minute}
	r, err := c.Do(rq)
	if err != nil {
		return false, err
	}
	defer r.Body.Close()
	if r.StatusCode == 304 {
		return false, nil
	}
	if r.StatusCode != 200 {
		return false, fmt.Errorf("zdroj odpověděl %s", r.Status)
	}
	zp := dir + "/gtfs.zip"
	f, err := os.Create(zp)
	if err != nil {
		return false, err
	}
	defer os.Remove(zp)
	n, err := io.Copy(f, r.Body)
	f.Close()
	if err != nil || r.ContentLength > 0 && n != r.ContentLength {
		return false, fmt.Errorf("stahování se nedokončilo (%d B): %v", n, err)
	}
	cmd := exec.Command(binPath(), "gtfs", zp, dir+"/transit.bin", r.Header.Get("Last-Modified"))
	cmd.Env = append(os.Environ(), "GOMAXPROCS=1", "GOMEMLIMIT=900MiB", "FRONT=")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return true, cmd.Run()
}
