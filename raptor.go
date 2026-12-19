package main

import (
	"math"
	"slices"
	"sort"
	"sync"
)

// ---- Hledání spojení po kolech (RAPTOR): kolo k najde nejlepší příjezdy s nejvýš k jízdami, takže vyjdou
// zároveň spojení rychlá i ta s méně přestupy. Dopředu i pozpátku běží tentýž kód, pozpátku jen s otočeným časem.
const tInf = math.MaxInt32

type TOpt struct {
	modes   uint32 // bitová maska dopravních prostředků
	wheel   bool
	rides   int // nejvýš jízd
	change  int32
	noNight bool
	maxTime int32
}
type tAccess struct {
	stop uint32
	sec  int32
}
type tRide struct {
	pat, trip   uint32
	off         int32 // posun dne spoje: -1 = vyjel předchozí den
	from, to    uint32
	board, down uint32 // pořadí ve vzoru po směru jízdy
}
type tJourney struct {
	rides  []tRide
	access tAccess // od začátku k první zastávce
	egress tAccess
	dep    int32 // odchod z místa a příchod na místo, sekundy od půlnoci dne dotazu
	arr    int32
}

const (
	mTrain = 1 << iota
	mBus
	mTram
	mMetro
	mTrolley
	mFerry
	mCable
)

var tModes = []string{"train", "bus", "tram", "metro", "trolleybus", "ferry", "cable"}

func modeOf(t uint16) int {
	switch {
	case t == 2 || t >= 100 && t < 200:
		return 0
	case t == 0 || t >= 900 && t < 1000:
		return 2
	case t == 1 || t == 12 || t >= 400 && t < 500:
		return 3
	case t == 11 || t >= 800 && t < 900:
		return 4
	case t == 4 || t >= 1000 && t < 1100 || t == 1200:
		return 5
	case t >= 5 && t <= 7 || t >= 1300 && t < 1500:
		return 6
	}
	return 1
}

type tFrom struct {
	pat, trip  uint32
	off        int32
	board, pos uint32
}
type tLayer struct {
	t     []int32 // nejlepší čas na zastávce v tomto kole
	ride  []int32 // čas příjezdu přímo spojem, z něj se počítají přestupy
	by    []tFrom
	walk  []int32 // odkud se přišlo pěšky, -1 = přijelo se
	dirty []uint32
}
type tSearch struct {
	l      []tLayer
	best   []int32
	rode   []int32 // nejlepší příjezd přímo spojem: i když se sem dá dojít dřív, pěšky dál se smí jen z něj
	mark   []bool
	marked []uint32
	drove  []uint32
	first  []int32 // vzor → nejdřívější pozice
	queue  []uint32
}

var tPool sync.Pool

func (t *Transit) search(rounds int) *tSearch {
	q, _ := tPool.Get().(*tSearch)
	if q == nil || len(q.best) != len(t.stops) || len(q.first) != len(t.pats) || len(q.l) < rounds+1 {
		n := len(t.stops)
		q = &tSearch{best: make([]int32, n), rode: make([]int32, n), mark: make([]bool, n), first: make([]int32, len(t.pats)), l: make([]tLayer, rounds+1)}
		for i := range q.l {
			q.l[i] = tLayer{t: fill(n), ride: fill(n), by: make([]tFrom, n), walk: fill(n)}
		}
		for i := range q.first {
			q.first[i] = -1
		}
	}
	for i := range q.best {
		q.best[i], q.rode[i] = tInf, tInf
	}
	for i := range q.l { // maže se jen to, co minulé hledání zapsalo
		for _, s := range q.l[i].dirty {
			q.l[i].t[s], q.l[i].ride[s], q.l[i].walk[s] = tInf, tInf, -1
		}
		q.l[i].dirty = q.l[i].dirty[:0]
	}
	q.marked = q.marked[:0]
	clear(q.mark)
	return q
}
func fill(n int) []int32 {
	a := make([]int32, n)
	for i := range a {
		a[i] = tInf
	}
	return a
}
func (t *Transit) active(service uint32, day int) bool {
	return day >= 0 && day < tWords*64 && t.days[int(service)*tWords+day/64]>>(day%64)&1 == 1
}

// next najde nejlepší spoj vzoru, do kterého se dá na pozici i nasednout v čase c nebo později (v otočeném čase).
func (t *Transit) next(p *TPat, i uint32, c int32, day int, dir int32, o *TOpt) (trip uint32, off, at int32) {
	return t.nextIn(p, i, c, day, dir, o, tDays[:])
}

var tDays = [3]int32{0, -1, 1} // dnešní spoje, včerejší po půlnoci a zítřejší

func (t *Transit) nextIn(p *TPat, i uint32, c int32, day int, dir int32, o *TOpt, days []int32) (trip uint32, off, at int32) {
	at = tInf
	for _, k := range days {
		if dir == 1 {
			want := int64(c) - int64(k)*86400
			j := uint32(sort.Search(int(p.NTrip), func(x int) bool { return int64(t.times[p.Times+uint32(x)*p.NStop+i].Dep) >= want }))
			for ; j < p.NTrip; j++ {
				v := int32(t.times[p.Times+j*p.NStop+i].Dep) + k*86400
				if v >= at {
					break
				}
				if x := &t.trips[p.Trips+j]; t.active(x.Service, day+int(k)) && (!o.wheel || x.Wheel == 1) {
					trip, off, at = j, k, v
					break
				}
			}
			continue
		}
		want := int64(-c) - int64(k)*86400 // pozpátku: příjezd nejpozději v tomto čase
		j := sort.Search(int(p.NTrip), func(x int) bool { return int64(t.times[p.Times+uint32(x)*p.NStop+i].Arr) > want }) - 1
		for ; j >= 0; j-- {
			v := -(int32(t.times[p.Times+uint32(j)*p.NStop+i].Arr) + k*86400)
			if v >= at {
				break
			}
			if x := &t.trips[p.Trips+uint32(j)]; t.active(x.Service, day+int(k)) && (!o.wheel || x.Wheel == 1) {
				trip, off, at = uint32(j), k, v
				break
			}
		}
	}
	return
}

// run prohledá spojení od přístupových zastávek. start je v čase podle směru, vrací stav pro sestavení výsledků
// a pro každé kolo cílovou zastávku, pokud dané kolo přineslo lepší příjezd.
func (t *Transit) run(q *tSearch, from []tAccess, to map[uint32]int32, start int32, day int, dir int32, o *TOpt) (ends []int64) {
	target, limit := int32(tInf), int64(start)+int64(o.maxTime)
	set := func(k int, s uint32, v int32) bool {
		l := &q.l[k]
		if v >= q.best[s] || v >= target || int64(v) > limit {
			return false
		}
		if l.t[s] == tInf && l.ride[s] == tInf {
			l.dirty = append(l.dirty, s)
		}
		l.t[s], q.best[s] = v, v
		if !q.mark[s] {
			q.mark[s] = true
			q.marked = append(q.marked, s)
		}
		return true
	}
	for _, a := range from {
		if set(0, a.stop, start+a.sec) {
			q.l[0].walk[a.stop] = -1
		}
	}
	ends = make([]int64, o.rides+1)
	for k := range ends {
		ends[k] = -1
	}
	nopickup, nodrop := uint8(1), uint8(2)
	if dir == -1 {
		nopickup, nodrop = 2, 1
	}
	for k := 1; k <= o.rides && len(q.marked) > 0; k++ {
		q.queue = q.queue[:0]
		for _, s := range q.marked {
			q.mark[s] = false
			for _, x := range t.sp[t.spAt[s]:t.spAt[s+1]] {
				p, pos := x.A, int32(x.B)
				r := &t.routes[t.pats[p].Route]
				if o.modes>>modeOf(r.Type)&1 == 0 || o.noNight && r.Night == 1 {
					continue
				}
				if dir == -1 {
					pos = int32(t.pats[p].NStop) - 1 - pos
				}
				if f := q.first[p]; f < 0 {
					q.queue = append(q.queue, p)
					q.first[p] = pos
				} else if pos < f {
					q.first[p] = pos
				}
			}
		}
		q.marked, q.drove = q.marked[:0], q.drove[:0]
		prev, cur := &q.l[k-1], &q.l[k]
		slack := o.change
		if k == 1 {
			slack = 0
		}
		for _, pi := range q.queue {
			p := &t.pats[pi]
			for dk := range tDays { // spoje z různých dnů se mohou předjíždět, každý den se proto prochází zvlášť
				on, at, off := false, uint32(0), int32(0)
				var board uint32
				for j := uint32(q.first[pi]); j < p.NStop; j++ {
					i := j
					if dir == -1 {
						i = p.NStop - 1 - j
					}
					s, fl := t.pstop[p.Stops+i], t.pflag[p.Stops+i]
					x := p.Times + at*p.NStop + i
					if on && fl&nodrop == 0 && (!o.wheel || t.stops[s].Wheel != 2) {
						v := int32(t.times[x].Arr) + off*86400
						if dir == -1 {
							v = -(int32(t.times[x].Dep) + off*86400)
						}
						if v < q.rode[s] && v < target && int64(v) <= limit {
							if cur.t[s] == tInf && cur.ride[s] == tInf {
								cur.dirty = append(cur.dirty, s)
							}
							q.rode[s], cur.ride[s], cur.by[s] = v, v, tFrom{pi, at, off, board, i}
							q.drove = append(q.drove, s)
						}
						if set(k, s, v) {
							cur.walk[s] = -1
							if e, ok := to[s]; ok && v+e < target {
								target, ends[k] = v+e, int64(s)
							}
						}
					}
					if c := prev.t[s]; c != tInf && fl&nopickup == 0 && (!o.wheel || t.stops[s].Wheel != 2) {
						c += slack
						now := int32(tInf)
						if on {
							now = int32(t.times[x].Dep) + off*86400
							if dir == -1 {
								now = -(int32(t.times[x].Arr) + off*86400)
							}
						}
						if c <= now {
							if tr, of, v := t.nextIn(p, i, c, day, dir, o, tDays[dk:dk+1]); v < now {
								on, at, off, board = true, tr, of, i
							}
						}
					}
				}
			}
			q.first[pi] = -1
		}
		for _, s := range q.drove { // pěší přestupy jen ze zastávek, kam se v tomto kole přijelo
			v := cur.ride[s]
			for _, x := range t.walk[t.walkAt[s]:t.walkAt[s+1]] {
				w := v + int32(x.B)
				if set(k, x.A, w) {
					cur.walk[x.A] = int32(s)
					if e, ok := to[x.A]; ok && w+e < target {
						target, ends[k] = w+e, int64(x.A)
					}
				}
			}
		}
	}
	for _, s := range q.marked {
		q.mark[s] = false
	}
	return
}

// trace složí jízdy od cíle zpět k začátku a vrátí je po směru cesty.
func (t *Transit) trace(q *tSearch, k int, end uint32, from []tAccess, to map[uint32]int32, dir int32) (j tJourney) {
	s := end
	j.egress = tAccess{end, to[end]}
	for ; k > 0; k-- {
		if w := q.l[k].walk[s]; w >= 0 && w != tInf {
			s = uint32(w)
		}
		b := q.l[k].by[s]
		r := tRide{pat: b.pat, trip: b.trip, off: b.off, board: b.board, down: b.pos}
		if dir == -1 {
			r.board, r.down = b.pos, b.board
		}
		p := &t.pats[b.pat]
		r.from, r.to = t.pstop[p.Stops+r.board], t.pstop[p.Stops+r.down]
		j.rides = append(j.rides, r)
		s = t.pstop[p.Stops+b.board]
	}
	for _, a := range from {
		if a.stop == s && (j.access.stop != s || a.sec < j.access.sec || len(j.rides) == 0) {
			j.access = a
		}
	}
	if j.access.stop != s {
		for _, a := range from {
			if a.stop == s {
				j.access = a
			}
		}
	}
	if dir == 1 {
		slices.Reverse(j.rides)
	} else {
		j.access, j.egress = j.egress, j.access
	}
	return
}
func (t *Transit) depOf(r tRide) int32 {
	p := &t.pats[r.pat]
	return int32(t.times[p.Times+r.trip*p.NStop+r.board].Dep) + r.off*86400
}
func (t *Transit) arrOf(r tRide) int32 {
	p := &t.pats[r.pat]
	return int32(t.times[p.Times+r.trip*p.NStop+r.down].Arr) + r.off*86400
}
func (t *Transit) between(a, b uint32) int32 {
	if a == b {
		return 0
	}
	for _, x := range t.walk[t.walkAt[a]:t.walkAt[a+1]] {
		if x.A == b {
			return int32(x.B)
		}
	}
	return tInf
}

// tighten posune jízdy co nejblíž k sobě: proč čekat hodinu na přestupu, když dřívější spoj stačí stihnout později.
func (t *Transit) tighten(j *tJourney, day int, dir int32, o *TOpt) {
	n := len(j.rides)
	if dir == 1 {
		for i := n - 2; i >= 0; i-- {
			r := &j.rides[i]
			lim := t.depOf(j.rides[i+1]) - o.change - t.between(r.to, j.rides[i+1].from)
			p := &t.pats[r.pat]
			if tr, off, v := t.next(p, r.down, -lim, day, -1, o); v != tInf && -v > t.arrOf(*r) {
				r.trip, r.off = tr, off
			}
		}
	} else {
		for i := 1; i < n; i++ {
			r := &j.rides[i]
			from := t.arrOf(j.rides[i-1]) + o.change + t.between(j.rides[i-1].to, r.from)
			if tr, off, v := t.next(&t.pats[r.pat], r.board, from, day, 1, o); v < t.depOf(*r) {
				r.trip, r.off = tr, off
			}
		}
	}
	// K první a od poslední jízdy může vést ještě krátký přesun mezi sousedními zastávkami
	j.dep = t.depOf(j.rides[0]) - t.between(j.access.stop, j.rides[0].from) - j.access.sec
	j.arr = t.arrOf(j.rides[n-1]) + t.between(j.rides[n-1].to, j.egress.stop) + j.egress.sec
}

// plan vrátí spojení od času t (dir 1) nebo s příjezdem do času t (dir -1), bez zbytečně horších.
func (t *Transit) plan(from, to []tAccess, at int32, day int, dir int32, o *TOpt, want int) (out []tJourney) {
	a, b := from, to
	if dir == -1 {
		a, b = to, from
	}
	goal := map[uint32]int32{}
	for _, x := range b {
		if v, ok := goal[x.stop]; !ok || x.sec < v {
			goal[x.stop] = x.sec
		}
	}
	start := at * dir
	for try := 0; try < want+6 && len(out) < want*2; try++ {
		q := t.search(o.rides)
		ends := t.run(q, a, goal, start, day, dir, o)
		next := int32(tInf)
		for k, e := range ends {
			if e < 0 {
				continue
			}
			j := t.trace(q, k, uint32(e), a, goal, dir)
			t.tighten(&j, day, dir, o)
			out = append(out, j)
			if v := map[int32]int32{1: j.dep, -1: -j.arr}[dir]; v < next {
				next = v
			}
		}
		tPool.Put(q)
		if next == tInf {
			break
		}
		start = max(next, start) + 60
	}
	var keep []tJourney
	for i, x := range out {
		worse := false
		for k, y := range out {
			if i != k && y.dep >= x.dep && y.arr <= x.arr && len(y.rides) <= len(x.rides) && (y.dep > x.dep || y.arr < x.arr || len(y.rides) < len(x.rides) || k < i) {
				worse = true
				break
			}
		}
		if !worse {
			keep = append(keep, x)
		}
	}
	sort.SliceStable(keep, func(i, j int) bool {
		if keep[i].dep != keep[j].dep {
			return keep[i].dep < keep[j].dep
		}
		return keep[i].arr < keep[j].arr
	})
	if len(keep) > want {
		if dir == 1 {
			keep = keep[:want]
		} else {
			keep = keep[len(keep)-want:]
		}
	}
	return keep
}
