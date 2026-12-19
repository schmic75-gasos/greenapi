package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// ---- Historie: přidává se jen na konec, index má pevné záznamy, takže čas se hledá půlením.
type HEntry struct {
	Off  uint64
	Time int64
	Key  uint64
	Box  Box
	Len  uint32
	Act  uint32 // 1 vznik, 2 změna, 3 smazání, 4 posun geometrie, 255 konec dávky (Key = číslo dávky)
}

const hsize = int(unsafe.Sizeof(HEntry{}))

type History struct {
	dat, idx          *os.File
	n                 int
	pos               int64
	lastSeq, lastTime int64
}

func openHistory(dir string) (h *History, err error) {
	h = &History{}
	if h.dat, err = os.OpenFile(dir+"/history.dat", os.O_RDWR|os.O_CREATE, 0o644); err != nil {
		return nil, err
	}
	if h.idx, err = os.OpenFile(dir+"/history.idx", os.O_RDWR|os.O_CREATE, 0o644); err != nil {
		return nil, err
	}
	st, _ := h.idx.Stat()
	h.n = int(st.Size()) / hsize
	for h.n > 0 { // nedokončená dávka po výpadku se zahodí
		e := h.entry(h.n - 1)
		if e.Act == 255 {
			h.lastSeq, h.lastTime, h.pos = int64(e.Key), e.Time, int64(e.Off)
			break
		}
		h.n--
	}
	if err = h.idx.Truncate(int64(h.n * hsize)); err != nil {
		return nil, err
	}
	return h, h.dat.Truncate(h.pos)
}
func (h *History) entry(i int) HEntry {
	var e [1]HEntry
	h.idx.ReadAt(sliceBytes(e[:]), int64(i*hsize))
	return e[0]
}
func (h *History) load(e HEntry) (old, now *Obj, err error) {
	b := make([]byte, e.Len)
	if _, err = h.dat.ReadAt(b, int64(e.Off)); err != nil {
		return
	}
	n := binary.LittleEndian.Uint32(b)
	if n > 0 {
		old = decode(b[4:4+n], noDict)
	}
	if int(4+n) < len(b) {
		now = decode(b[4+n:], noDict)
	}
	return
}

type Change struct {
	Key      uint64
	Act      uint32
	Old, New *Obj
}

func (h *History) append(seq, ts int64, cs []Change) error {
	var dat []byte
	idx := make([]HEntry, 0, len(cs)+1)
	for _, c := range cs {
		at := len(dat)
		dat = append(dat, 0, 0, 0, 0)
		b := emptyBox()
		if c.Old != nil {
			dat = c.Old.encode(dat, noDict)
			b.union(c.Old.Box)
		}
		binary.LittleEndian.PutUint32(dat[at:], uint32(len(dat)-at-4))
		if c.New != nil {
			dat = c.New.encode(dat, noDict)
			b.union(c.New.Box)
		}
		idx = append(idx, HEntry{uint64(h.pos) + uint64(at), ts, c.Key, b, uint32(len(dat) - at), c.Act})
	}
	end := h.pos + int64(len(dat))
	idx = append(idx, HEntry{Off: uint64(end), Time: ts, Key: uint64(seq), Box: emptyBox(), Act: 255})
	if _, err := h.dat.WriteAt(dat, h.pos); err != nil {
		return err
	}
	if err := h.dat.Sync(); err != nil {
		return err
	}
	if _, err := h.idx.WriteAt(sliceBytes(idx), int64(h.n*hsize)); err != nil {
		return err
	}
	if err := h.idx.Sync(); err != nil {
		return err
	}
	h.n, h.pos, h.lastSeq, h.lastTime = h.n+len(idx), end, seq, ts
	return nil
}

// after vrátí první záznam s časem > t.
func (h *History) after(t int64) int {
	lo, hi := 0, h.n
	for lo < hi {
		if m := (lo + hi) / 2; h.entry(m).Time > t {
			hi = m
		} else {
			lo = m + 1
		}
	}
	return lo
}
func (h *History) each(from int, fn func(HEntry) bool) {
	buf := make([]HEntry, 4096)
	for i, n := from, h.n; i < n; {
		k := min(len(buf), n-i)
		if _, err := h.idx.ReadAt(sliceBytes(buf[:k]), int64(i*hsize)); err != nil {
			return
		}
		for _, e := range buf[:k] {
			if !fn(e) {
				return
			}
		}
		i += k
	}
}
func (h *History) since(seq int64, fn func(HEntry, *Obj, *Obj)) (err error) {
	i := h.n
	for i > 0 {
		if e := h.entry(i - 1); e.Act == 255 && int64(e.Key) <= seq {
			break
		}
		i--
	}
	h.each(i, func(e HEntry) bool {
		if e.Act != 255 {
			var a, b *Obj
			if a, b, err = h.load(e); err != nil {
				return false
			}
			fn(e, a, b)
		}
		return true
	})
	return
}
func (h *History) start() int64 {
	if h.n == 0 {
		return math.MaxInt64
	}
	return h.entry(0).Time
}

// past sestaví stav k danému času: pro každý později změněný objekt jeho tehdejší podobu.
func (s *Store) past(t int64) (map[uint64]*Obj, error) {
	if t < s.seg0() {
		return nil, fmt.Errorf("stav mapy je k dispozici až od %s", iso(s.seg0()))
	}
	m, n := map[uint64]*Obj{}, 0
	var err error
	s.hist.each(s.hist.after(t), func(e HEntry) bool {
		if e.Act == 255 {
			return true
		}
		if _, ok := m[e.Key]; !ok {
			var old *Obj
			if old, _, err = s.hist.load(e); err != nil {
				return false
			}
			m[e.Key] = old
			if n++; n > 400000 {
				err = errors.New("mezi zvoleným časem a dneškem je příliš mnoho změn")
				return false
			}
		}
		return true
	})
	return m, err
}

// seg0 je čas, od kterého máme souvislou historii.
func (s *Store) seg0() int64 {
	if s.hist.n == 0 {
		return s.time
	}
	return s.hist.start() - 60
}
func iso(t int64) string { return time.Unix(t, 0).UTC().Format(time.RFC3339) }

// ---- osmChange
type oscObj struct {
	ID   int64     `xml:"id,attr"`
	Ver  int32     `xml:"version,attr"`
	TS   time.Time `xml:"timestamp,attr"`
	CS   int64     `xml:"changeset,attr"`
	User string    `xml:"user,attr"`
	Lat  string    `xml:"lat,attr"`
	Lon  string    `xml:"lon,attr"`
	Tag  []struct {
		K string `xml:"k,attr"`
		V string `xml:"v,attr"`
	} `xml:"tag"`
	Nd []struct {
		Ref int64 `xml:"ref,attr"`
	} `xml:"nd"`
	Mem []struct {
		Type string `xml:"type,attr"`
		Ref  int64  `xml:"ref,attr"`
		Role string `xml:"role,attr"`
	} `xml:"member"`
}
type Edit struct {
	Del  bool
	O    *Obj
	User string
}

// Update popisuje poslední stažení změn pro /v1/status.
type Update struct {
	Source, Err string
	At          int64
}

func parseCoord(s string) int32 {
	f, _ := strconv.ParseFloat(s, 64)
	return int32(math.Round(f * 1e7))
}
func parseOSC(r io.Reader) (out []Edit, err error) {
	d, del := xml.NewDecoder(bufio.NewReaderSize(r, 1<<16)), false
	for {
		t, e := d.Token()
		if e == io.EOF {
			return out, nil
		}
		if e != nil {
			return nil, e
		}
		st, ok := t.(xml.StartElement)
		if !ok {
			continue
		}
		ty := uint8(slices.Index(typeName[:], st.Name.Local) & 0xff)
		if ty > REL {
			del = st.Name.Local == "delete" || del && st.Name.Local != "create" && st.Name.Local != "modify"
			continue
		}
		var x oscObj
		if e = d.DecodeElement(&x, &st); e != nil {
			return nil, e
		}
		o := &Obj{T: ty, ID: x.ID, Ver: x.Ver, TS: x.TS.Unix(), CS: x.CS}
		if ty == NODE {
			o.Pt = Pt{parseCoord(x.Lat), parseCoord(x.Lon)}
		}
		for _, t := range x.Tag {
			o.Tags = append(o.Tags, Tag{t.K, t.V})
		}
		for _, n := range x.Nd {
			o.Refs = append(o.Refs, n.Ref)
		}
		for _, m := range x.Mem {
			if i := slices.Index(typeName[:], m.Type); i >= 0 {
				o.Mem = append(o.Mem, Member{uint8(i), m.Ref, m.Role})
			}
		}
		out = append(out, Edit{del, o, x.User})
	}
}

// apply zapracuje dávku. Výpočet běží bez zámku, zámek se drží jen při závěrečném zápisu.
func (s *Store) apply(seq, ts int64, edits []Edit) error {
	s.wm.Lock()
	defer s.wm.Unlock()
	nc := s.seg.nodes.cursor()
	ver, order := map[uint64][]Edit{}, []uint64{} // v dávce může být objekt vícekrát, historie si nechá všechny verze
	for _, e := range edits {
		k := e.O.Key()
		if len(ver[k]) == 0 {
			order = append(order, k)
		}
		ver[k] = append(ver[k], e)
	}
	locs := map[int64]Pt{}
	loc := func(id int64) Pt {
		if p, ok := locs[id]; ok {
			return p
		}
		return s.loc(id, nc)
	}
	var cs []Change
	who := contribLine{Seq: seq, Day: time.Unix(ts, 0).In(zonePrague).Format("2006-01-02"), U: map[string][3]int32{}, CS: map[int64]string{}}
	res := map[uint64]*Obj{}
	put := func(k uint64, old, now *Obj, act uint32) {
		cs = append(cs, Change{k, act, old, now})
		res[k] = now
	}
	act := func(old, now *Obj) uint32 {
		if now == nil {
			return 3
		} else if old == nil {
			return 1
		}
		return 2
	}
	credit := func(e Edit, old *Obj, a uint32) {
		if e.User == "" {
			return
		}
		who.CS[e.O.CS] = e.User
		if e.O.T == NODE && len(e.O.Tags) == 0 && (old == nil || len(old.Tags) == 0) {
			return // lomové body cest se do součtů nepočítají
		}
		n := who.U[e.User]
		n[a-1]++
		who.U[e.User] = n
	}
	// chain zapíše postupně všechny verze objektu z dávky, platí poslední.
	chain := func(k uint64, old *Obj, prep func(*Obj)) {
		for _, e := range ver[k] {
			if e.Del {
				if old != nil {
					put(k, old, nil, 3)
					credit(e, old, 3)
				}
				old = nil
				continue
			}
			prep(e.O)
			put(k, old, e.O, act(old, e.O))
			credit(e, old, act(old, e.O))
			old = e.O

		}
	}
	moved := map[int64]Pt{}
	for _, k := range order {
		if l := ver[k]; l[0].O.T == NODE {
			e, old := l[len(l)-1], s.Node(l[0].O.ID, nc)
			chain(k, old, (*Obj).fixBox)
			if e.Del {
				locs[e.O.ID] = Pt{noCoord, 0}
				continue
			}
			if old != nil && old.Pt != e.O.Pt {
				moved[e.O.ID] = old.Pt
			}
			locs[e.O.ID] = e.O.Pt
		}
	}
	for _, k := range order {
		if l := ver[k]; l[0].O.T == WAY {
			chain(k, s.Get(WAY, l[0].O.ID), func(o *Obj) {
				o.Pts = make([]Pt, len(o.Refs))
				for i, r := range o.Refs {
					o.Pts[i] = loc(r)
				}
				o.fixBox()
			})
		}
	}
	// Posunutý uzel mění tvar cest, které samy v dávce nejsou. Najdou se podle staré polohy uzlu.
	for id, at := range moved {
		s.parentWays(id, at, func(w *Obj) {
			if _, ok := res[w.Key()]; ok {
				return
			}
			n := *w
			n.dead = false
			n.Pts = slices.Clone(w.Pts)
			for i, r := range n.Refs {
				n.Pts[i] = loc(r)
			}
			n.fixBox()
			put(w.Key(), w, &n, 4)
		})
	}
	// Relace: nové a ty, kterým se změnil rozsah členů
	relBox := func(o *Obj) Box {
		b := emptyBox()
		for _, m := range o.Mem {
			if m.T == NODE {
				b.add(loc(m.ID))
			} else if x, ok := res[okey(m.T, m.ID)]; ok {
				if x != nil {
					b.union(x.Box)
				}
			} else if x := s.Get(m.T, m.ID); x != nil {
				b.union(x.Box)
			}
		}
		return b
	}
	for _, k := range order {
		if l := ver[k]; l[0].O.T == REL {
			chain(k, s.Get(REL, l[0].O.ID), func(o *Obj) { o.Box = relBox(o) })
		}
	}
	for _, c := range slices.Clone(cs) {
		if c.New == nil || c.Old == nil || c.New.T == REL || c.New.Box == c.Old.Box {
			continue
		}
		s.parentRels(c.New.T, c.New.ID, func(r *Obj) {
			if _, ok := res[r.Key()]; ok {
				return
			}
			if b := relBox(r); b != r.Box {
				n := *r
				n.dead, n.Box = false, b
				put(r.Key(), r, &n, 4)
			}
		})
	}
	if err := s.hist.append(seq, ts, cs); err != nil {
		return err
	}
	border := false
	for _, c := range cs {
		for _, o := range []*Obj{c.Old, c.New} {
			border = border || o != nil && o.T == REL && isAdmin(o) > 0 && c.Act != 4
		}
	}
	s.lock()
	for _, c := range cs {
		s.install(c.Key, c.New, c.Key>>62 == uint64(NODE))
	}
	s.seq, s.time = seq, ts
	atomic.AddInt64(&s.gen, 1)
	s.mu.Unlock()
	if border {
		go func() {
			s.mu.RLock()
			t := &Store{seg: s.seg, dead: s.dead, delta: s.delta, dterm: s.dterm, grid: s.grid, big: s.big, nloc: s.nloc}
			t.loadAdmins()
			s.mu.RUnlock()
			s.lock()
			s.adm = t.adm
			s.mu.Unlock()
		}()
	}
	if st := s.stats.Load(); st != nil {
		st.apply(s, cs)
	}
	s.contrib.write(who)
	if s.graph != nil {
		s.graph.update(s, cs)
	}
	return nil
}

// ---- Minutová replikace
func seqPath(n int64) string {
	p := fmt.Sprintf("%09d", n)
	return p[:3] + "/" + p[3:6] + "/" + p[6:]
}

var client = &http.Client{Timeout: 12 * time.Second}

func fetch(url string) (b []byte, err error) {
	for i := time.Duration(0); i < 3; i++ {
		time.Sleep(i * time.Second)
		if b, err = fetchOnce(url); err == nil || strings.Contains(err.Error(), " 404 ") {
			break
		}
	}
	return
}
func fetchOnce(url string) ([]byte, error) {
	rq, _ := http.NewRequest("GET", url, nil)
	rq.Header.Set("User-Agent", "osm-data-client/1.0")
	r, err := client.Do(rq)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %s", url, r.Status)
	}
	return io.ReadAll(io.LimitReader(r.Body, 512<<20))
}
func parseState(b []byte) (seq, ts int64) {
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "sequenceNumber="); ok {
			seq, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		}
		if v, ok := strings.CutPrefix(l, "timestamp="); ok {
			t, _ := time.Parse(time.RFC3339, strings.ReplaceAll(strings.TrimSpace(v), `\`, ""))
			ts = t.Unix()
		}
	}
	return
}

const planetURL = "https://planet.openstreetmap.org/replication/minute"

// border je obrys oblasti, podle kterého se ořezávají celosvětové dávky. Číslování dávek mají oba zdroje stejné.
func (s *Store) border() *Poly {
	if s.region != nil || time.Since(s.regionTry) < 10*time.Minute {
		return s.region
	}
	s.regionTry = time.Now()
	u := strings.TrimSuffix(strings.Replace(s.seg.Meta.UpdatesURL, "/replication/", "/polygons/", 1), "/minute") + ".poly"
	b, err := fetchOnce(u)
	if err != nil {
		return nil
	}
	var rs [][]Pt
	var cur []Pt
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) == 2 {
			lo, e1 := strconv.ParseFloat(f[0], 64)
			la, e2 := strconv.ParseFloat(f[1], 64)
			if e1 == nil && e2 == nil {
				cur = append(cur, mkPt(la, lo))
			}
		} else if len(cur) > 2 {
			rs, cur = append(rs, append(cur, cur[0])), nil
		}
	}
	s.region = newPoly(rs)
	return s.region
}

// clip nechá z celosvětové dávky jen to, co patří do oblasti nebo už v ní máme.
func (s *Store) clip(in []Edit) (out []Edit) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	nc, fresh := s.seg.nodes.cursor(), map[uint64]bool{}
	known := func(t uint8, id int64) bool {
		if fresh[okey(t, id)] {
			return true
		}
		if t == NODE {
			return s.loc(id, nc).Lat != noCoord
		}
		if o, ok := s.delta[okey(t, id)]; ok {
			return o != nil
		}
		return s.seg.find(okey(t, id)) >= 0
	}
	for t := NODE; t <= REL; t++ {
		for _, e := range in {
			if e.O.T != t {
				continue
			}
			ok := known(t, e.O.ID)
			if !e.Del && !ok {
				ok = t == NODE && s.region.has(e.O.Pt) || slices.ContainsFunc(e.O.Refs, func(r int64) bool { return known(NODE, r) }) ||
					slices.ContainsFunc(e.O.Mem, func(m Member) bool { return known(m.T, m.ID) })
			}
			if ok {
				fresh[e.O.Key()] = true
				out = append(out, e)
			}
		}
	}
	return
}

// catchUp stáhne vše, co chybí. Vrací počet zpracovaných dávek.
func (s *Store) catchUp(limit int) (int, error) {
	u := s.seg.Meta.UpdatesURL
	b, err := fetchOnce(u + "/state.txt")
	note := Update{Source: "openstreetmap.fr", At: time.Now().Unix()}
	if err != nil {
		note.Err = err.Error()
		b, err = nil, nil
	}
	defer func() { s.upd.Store(&note) }()
	last, lastTS := parseState(b)
	last = max(last, s.seq)
	own := last // dál už jen záloha z planet.openstreetmap.org, kterou je nutné oříznout
	s.border()
	if time.Now().Unix()-lastTS > 180 && s.region != nil {
		if b, e := fetchOnce(planetURL + "/state.txt"); e != nil {
			note.Err = e.Error()
		} else {
			if n, t := parseState(b); n > last && t > lastTS {
				last, lastTS, note.Source = n, t, "planet.openstreetmap.org"

			}
		}
	}
	type item struct {
		ed   []Edit
		ts   int64
		clip bool
		err  error
	}
	get := func(n int64) (x item) {
		from := u
		if n > own {
			from = planetURL
		}
		b, err := fetch(from + "/" + seqPath(n) + ".osc.gz")
		x.clip = from == planetURL
		if err != nil && !x.clip && s.region != nil { // dávka u hlavního zdroje nejde stáhnout, zkusí se druhý
			b, err = fetch(planetURL + "/" + seqPath(n) + ".osc.gz")
			x.clip = true
		}
		if err != nil {
			return item{err: err}
		}
		z, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return item{err: err}
		}
		x.ed, x.err = parseOSC(z)
		x.ts = lastTS - (last-n)*60 // dávky chodí po minutě, vlastní čas mají i jednotlivé objekty
		return
	}
	done := 0
	for s.seq < last && done < limit {
		k := min(int(last-s.seq), limit-done, 8)
		ch := make([]chan item, k)
		for i := range ch {
			ch[i] = make(chan item, 1)
			go func(n int64) { ch[i] <- get(n) }(s.seq + int64(i) + 1)
		}
		base := s.seq
		for i := range ch {
			x := <-ch[i]
			if x.err != nil {
				note.Err = x.err.Error()
				return done, x.err
			}
			if x.ts == 0 {
				x.ts = max(s.time+60, 0)
			}
			if x.clip {
				x.ed = s.clip(x.ed)
			}
			if err := s.apply(base+int64(i)+1, x.ts, x.ed); err != nil {
				return done, err
			}
			done++
		}
	}
	return done, nil
}
func (s *Store) follow(compactAt int) {

	for {
		s.followMu.Lock()
		if s.paused.Load() {
			s.followMu.Unlock()
			time.Sleep(time.Second)
			continue
		}
		t0 := time.Now()
		n, err := s.catchUp(500) // po částech, aby šlo zápis kdykoli pozastavit
		if err != nil {
			log.Printf("aktualizace: %v", err)
		} else if n > 1 {
			log.Printf("doplněno %d minut za %s, dávka %d", n, time.Since(t0).Round(time.Second), s.seq)
		}
		if len(s.delta)+len(s.nloc) > compactAt && s.compacting.CompareAndSwap(false, true) {
			go func() { // aktualizace mezitím běží dál
				defer s.compacting.Store(false)
				if err := s.compact(); err != nil {
					log.Printf("slučování: %v", err)
				}
			}()
		}
		s.followMu.Unlock()
		if n < 500 {
			time.Sleep(20 * time.Second)
		}
	}
}
