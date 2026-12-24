package main

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Dotazovací jazyk: Overpass QL plus rozšíření (reach:...), (open:...) a (text:"...").
const AREA uint8 = 3
const areaRel, areaWay = 3600000000, 2400000000

// qlMaxTimeout: nejdelší povolený čas dotazu nastavený přes [timeout:N]
const qlMaxTimeout = 180 * time.Second

type Set map[uint64]*Obj
type Query struct {
	s          *Store
	nc         *NodeCursor
	sets       map[string]Set
	out        Writer
	deadline   time.Time
	maxObj     int
	bbox       *Box
	past       map[uint64]*Obj
	pastTime   int64
	format     string
	csv        []string
	csvHead    bool
	csvSep     string
	src        string
	p          int
	examined   int
	timeoutSet bool // dotaz si sám nastavil [timeout:…]
	cur        *Obj
	vals       map[string]string // hodnota skupiny ve for
	made       int64
	diff       *diffRun
}
type Writer interface {
	Obj(o *Obj, mode OutMode, q *Query)
	Count(n [4]int)
}
type OutMode struct {
	Tags, Geom, Refs, Meta, Center, BB, Full bool
}

func (q *Query) fail(f string, a ...any) {
	line := 1 + strings.Count(q.src[:min(q.p, len(q.src))], "\n")
	panic(qlError(fmt.Sprintf("řádek %d: ", line) + fmt.Sprintf(f, a...)))
}

type qlError string

func (q *Query) ws() {
	for q.p < len(q.src) {
		r := q.src[q.p:]
		switch {
		case strings.ContainsRune(" \t\r\n", rune(r[0])):
			q.p++
		case strings.HasPrefix(r, "//"):
			if i := strings.IndexByte(r, '\n'); i >= 0 {
				q.p += i
			} else {
				q.p = len(q.src)
			}
		case strings.HasPrefix(r, "/*"):
			i := strings.Index(r, "*/")
			if i < 0 {
				q.fail("neukončený komentář")
			}
			q.p += i + 2
		default:
			return
		}
	}
}
func (q *Query) try(t string) bool {
	q.ws()
	if strings.HasPrefix(q.src[q.p:], t) {
		q.p += len(t)
		return true
	}
	return false
}
func (q *Query) need(t string) {
	if !q.try(t) {
		got := "konec dotazu"
		if q.p < len(q.src) {
			got = "„" + string([]rune(q.src[q.p:min(len(q.src), q.p+24)])[:min(12, len([]rune(q.src[q.p:min(len(q.src), q.p+24)])))]) + "“"
		}
		q.fail("čekám „%s“, je tu %s", t, got)
	}
}
func isWord(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
func (q *Query) word() string {
	q.ws()
	i := q.p
	for q.p < len(q.src) && isWord(q.src[q.p]) {
		q.p++
	}
	return q.src[i:q.p]
}
func (q *Query) peekWord() string { p := q.p; w := q.word(); q.p = p; return w }
func (q *Query) str() string {
	q.ws()
	if q.p >= len(q.src) {
		q.fail("čekám text")
	}
	c := q.src[q.p]
	if c != '"' && c != '\'' {
		i := q.p
		for q.p < len(q.src) && (isWord(q.src[q.p]) || q.src[q.p] == ':' || q.src[q.p] == '-' || q.src[q.p] == '.' || q.src[q.p] >= 128) {
			q.p++
		}
		if i == q.p {
			q.fail("čekám text nebo hodnotu")
		}
		return q.src[i:q.p]
	}
	q.p++
	var b strings.Builder
	for q.p < len(q.src) && q.src[q.p] != c {
		if q.src[q.p] == '\\' && q.p+1 < len(q.src) {
			q.p++
			switch q.src[q.p] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case '"', '\'', '\\':
				b.WriteByte(q.src[q.p])
			default:
				b.WriteByte('\\')
				b.WriteByte(q.src[q.p])
			}
		} else {
			b.WriteByte(q.src[q.p])
		}
		q.p++
	}
	if q.p >= len(q.src) {
		q.fail("neukončený text v uvozovkách")
	}
	q.p++
	return b.String()
}
func (q *Query) num() float64 {
	q.ws()
	i := q.p
	for q.p < len(q.src) && strings.IndexByte("+-.0123456789eE", q.src[q.p]) >= 0 {
		q.p++
	}
	f, err := strconv.ParseFloat(q.src[i:q.p], 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		q.fail("čekám číslo")
	}
	return f
}
func (q *Query) int() int64 {
	q.ws()
	i := q.p
	for q.p < len(q.src) && (q.src[q.p] >= '0' && q.src[q.p] <= '9' || q.src[q.p] == '-') {
		q.p++
	}
	n, err := strconv.ParseInt(q.src[i:q.p], 10, 64)
	if err != nil {
		q.fail("čekám celé číslo")
	}
	return n
}
func (q *Query) name() string { // .jmeno
	if q.try(".") {
		return q.word()
	}
	return "_"
}
func (q *Query) into() string {
	if q.try("->") {
		q.need(".")
		return q.word()
	}
	return "_"
}
func mkPt(la, lo float64) Pt {
	return Pt{int32(math.Round(max(-90, min(90, la)) * 1e7)), int32(math.Round(max(-180, min(180, lo)) * 1e7))}
}
func (q *Query) box() *Box {
	a := [4]float64{}
	for i := range a {
		if i > 0 {
			q.need(",")
		}
		a[i] = q.num()
	}
	s, n := mkPt(a[0], a[1]), mkPt(a[2], a[3])
	if s.Lat > n.Lat || s.Lon > n.Lon {
		q.fail("bbox má mít pořadí jih, západ, sever, východ")
	}
	return &Box{s.Lat, s.Lon, n.Lat, n.Lon}
}
func parseTime(s string) (int64, bool) {
	for _, f := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.Parse(f, s); err == nil {
			return t.Unix(), true
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 { // „24h“ = před 24 hodinami
		return time.Now().Add(-d).Unix(), true
	}
	return 0, false
}
func (q *Query) time() int64 {
	s := q.str()
	t, ok := parseTime(s)
	if !ok {
		q.fail("čas „%s“ má být třeba 2026-12-18T10:00:00Z nebo 24h", s)
	}
	return t
}

// runQL vyhodnotí celý dotaz. Volající drží s.mu.RLock.
func (s *Store) runQL(src string, limit time.Duration, maxObj int, open func(q *Query) (Writer, error)) (q *Query, err error) {
	q = &Query{s: s, nc: s.seg.nodes.cursor(), sets: map[string]Set{"_": {}}, vals: map[string]string{}, deadline: time.Now().Add(limit), maxObj: maxObj, format: "json", src: src, csvHead: true, csvSep: "\t"}
	defer func() {
		if r := recover(); r != nil {
			switch e := r.(type) {
			case qlError:
				err = errors.New(string(e))
			case error:
				if e == errTimeout || e == errTooBig {
					err = e
					return
				}
				panic(r)
			default:
				panic(r)
			}
		}
	}()
	settings := false
	for q.try("[") {
		settings = true
		switch k := q.word(); k {
		case "out":
			q.need(":")
			q.format = q.word()
			if q.format == "csv" {
				q.need("(")
				for {
					if q.try("::") {
						q.csv = append(q.csv, "::"+q.word())
					} else {
						q.csv = append(q.csv, q.str())
					}
					if !q.try(",") {
						break
					}
				}
				if q.try(";") {
					q.csvHead = q.word() != "false"
					if q.try(";") {
						q.csvSep = q.str()
					}
				}
				q.need(")")
			}
		case "timeout": // jako Overpass: nejvýš 180 s, výchozí limit platí bez nastavení
			q.need(":")
			if d := time.Duration(q.int()) * time.Second; d > 0 {
				q.deadline = time.Now().Add(min(d, max(limit, qlMaxTimeout)))
				q.timeoutSet = true
			}
		case "maxsize":
			q.need(":")
			q.int()
		case "bbox":
			q.need(":")
			q.bbox = q.box()
		case "date":
			q.need(":")
			q.pastTime = q.time()
			if q.past, err = s.past(q.pastTime); err != nil {
				return q, err
			}
		case "diff", "adiff":
			q.need(":")
			q.diff = &diffRun{aug: k == "adiff"}
			from, to := q.time(), s.time
			if q.try(",") {
				to = q.time()
			}
			if from >= to {
				q.fail("první čas musí být dřívější než druhý")
			}
			for i, t := range []int64{from, to} {
				if t >= s.time {
					q.diff.past[i] = map[uint64]*Obj{}
				} else if q.diff.past[i], err = s.past(t); err != nil {
					return q, err
				}
			}
		default:
			q.fail("nastavení „%s“ neznám", k)
		}
		q.need("]")
	}
	if settings {
		q.need(";")
	}
	if !slices.Contains([]string{"json", "geojson", "csv", "xml"}, q.format) {
		q.fail("formát „%s“ neznám, umím json, geojson, csv a xml", q.format)
	}
	if q.out, err = open(q); err != nil {
		return q, err
	}
	body := func() {
		for q.ws(); q.p < len(q.src); q.ws() {
			q.statement()
		}
	}
	if q.diff == nil {
		body()
		return q, nil
	}
	var put func([]byte)
	switch w := q.out.(type) {
	case *jsonWriter:
		put = func(b []byte) { w.sep(); w.w.Write(b) }
	case *geoWriter:
		put = func(b []byte) { w.sep(); w.w.Write(b) }
	case *xmlWriter:
		put = func(b []byte) { w.w.Write(b) }
	default:
		q.fail("diff a adiff umí výstup json, geojson a xml")
	}
	q.runDiff(body, func(a string, old, now []byte) { put(diffText(q.format, a, old, now)) })
	return q, nil
}
func (q *Query) check() {
	if time.Now().After(q.deadline) {
		panic(errTimeout)
	}
}

func (q *Query) statement() {
	if q.try(";") {
		return
	}
	set, into := q.expr()
	if into != "" {
		q.sets[into] = set
	}
	q.need(";")
}

// expr vyhodnotí příkaz a vrátí množinu a její cílové jméno („“ = nic neukládat).
func (q *Query) expr() (Set, string) {
	q.check()
	q.ws()
	if q.p >= len(q.src) {
		q.fail("nečekaný konec dotazu")
	}
	switch c := q.src[q.p]; {
	case c == '(':
		return q.union()
	case c == '>' || c == '<':
		return q.recurse("_")
	case c == '.':
		n := q.name()
		q.ws()
		if q.p < len(q.src) && (q.src[q.p] == '>' || q.src[q.p] == '<') {
			return q.recurse(n)
		}
		switch q.peekWord() {
		case "out":
			q.word()
			q.output(q.sets[n])
			return nil, ""
		case "is_in":
			q.word()
			return q.isIn(n)
		case "map_to_area":
			q.word()
			return q.toArea(n)
		case "convert":
			q.word()
			return q.convert(n)
		case "compare":
			q.word()
			return q.compare(n)
		}
		return q.sets[n], q.into()
	}
	switch w := q.word(); w {
	case "node", "way", "rel", "relation", "nwr", "nw", "nr", "wr", "area":
		return q.query(w)
	case "out":
		q.output(q.sets["_"])
		return nil, ""
	case "is_in":
		return q.isIn("_")
	case "map_to_area":
		return q.toArea("_")
	case "make":
		return q.make()
	case "convert":
		return q.convert("_")
	case "compare":
		return q.compare(q.name())
	case "for":
		q.loopFor()
		return nil, ""
	case "complete":
		q.complete()
		return nil, ""
	case "foreach":
		in := q.name()
		name := q.into()
		start := q.p
		saved := q.sets[in]
		run := func(set Set) {
			q.p = start
			q.sets[name] = set
			q.block()
		}
		if len(saved) == 0 {
			q.skipBlock()
		}
		for _, o := range sorted(saved, false) {
			q.check()
			run(Set{setKey(o, saved): o})
		}
		return nil, ""
	case "if":
		q.need("(")
		v := q.evalTop(nil)
		q.need(")")
		if truth(v) {
			q.block()
		} else {
			q.skipBlock()
		}
		if q.peekWord() == "else" {
			q.word()
			if truth(v) {
				q.skipBlock()
			} else {
				q.block()
			}
		}
		return nil, ""
	case "":
		q.fail("čekám příkaz")
	default:
		q.fail("příkaz „%s“ neznám", w)
	}
	return nil, ""
}
func (q *Query) block() {
	q.need("{")
	for !q.try("}") {
		if q.p >= len(q.src) {
			q.fail("chybí „}“")
		}
		q.statement()
	}
	q.semi()
}

// semi dovolí blok bez středníku za „}“.
func (q *Query) semi() {
	q.ws()
	if q.p >= len(q.src) || q.src[q.p] != ';' {
		q.src = q.src[:q.p] + ";" + q.src[q.p:]
	}
}
func (q *Query) skipBlock() {
	q.need("{")
	for d := 1; d > 0; {
		q.ws()
		if q.p >= len(q.src) {
			q.fail("chybí „}“")
		}
		switch q.src[q.p] {
		case '{':
			d++
		case '}':
			d--
		case '"', '\'':
			q.str()
			continue
		}
		q.p++
	}
	if q.peekWord() != "else" {
		q.semi()
	}
}
func setKey(o *Obj, in Set) uint64 {
	if in[o.Key()] == o {
		return o.Key()
	}
	return okey(AREA, o.ID)<<0 | uint64(o.T)
}
func (q *Query) union() (Set, string) {
	q.need("(")
	res := Set{}
	diff := false
	for !q.try(")") {
		if q.try("-") {
			diff = true
		}
		set, into := q.expr()
		if into != "" && into != "_" {
			q.sets[into] = set
		}
		if diff {
			for k := range set {
				delete(res, k)
			}
		} else {
			for k, o := range set {
				res[k] = o
			}
		}
		if len(res) > q.maxObj {
			panic(errTooBig)
		}
		q.need(";")
	}
	return res, q.into()
}

// get čte objekt s ohledem na [date:...].
func (q *Query) get(t uint8, id int64) *Obj {
	if q.past != nil {
		if o, ok := q.past[okey(t, id)]; ok {
			return o
		}
	}
	if t == NODE {
		return q.s.Node(id, q.nc)
	}
	return q.s.Get(t, id)
}
func (q *Query) put(set Set, o *Obj) {
	set[o.Key()] = o
	if len(set) > q.maxObj {
		panic(errTooBig)
	}
}
func (q *Query) down(in Set, deep bool) Set {
	res := Set{}
	var ways []*Obj
	seen := map[int64]bool{}
	var rel func(o *Obj, again bool)
	rel = func(o *Obj, again bool) {
		for _, m := range o.Mem {
			if m.T == REL && !(deep || again) {
				continue
			}
			if m.T == REL {
				if seen[m.ID] {
					continue
				}
				seen[m.ID] = true
			}
			x := q.get(m.T, m.ID)
			if x == nil {
				continue
			}
			q.put(res, x)
			if m.T == WAY {
				ways = append(ways, x)
			} else if m.T == REL {
				rel(x, false)
			}
		}
	}
	for _, o := range in {
		if o.T == WAY {
			ways = append(ways, o)
		} else if o.T == REL {
			rel(o, false)
		}
	}
	for i, w := range ways {
		if i&255 == 0 {
			q.check()
		}
		for i, r := range w.Refs {
			if _, ok := res[okey(NODE, r)]; ok || w.Pts[i].Lat == noCoord {
				continue
			}
			n := q.s.Get(NODE, r)
			if q.past != nil || n == nil {
				n = &Obj{ID: r, Pt: w.Pts[i]}
				n.fixBox()
			}
			q.put(res, n)
		}
	}
	return res
}
func (q *Query) up(in Set, deep bool) Set {
	res := Set{}
	var todo []*Obj
	add := func(o *Obj) {
		if _, ok := res[o.Key()]; !ok {
			q.put(res, o)
			todo = append(todo, o)
		}
	}
	for _, o := range in {
		q.check()
		if o.T > REL {
			continue
		}
		if o.T == NODE {
			q.s.parentWays(o.ID, o.Pt, add)
		}
		q.s.parentRels(o.T, o.ID, add)
	}
	for i := 0; i < len(todo); i++ {
		if todo[i].T == WAY || deep {
			q.s.parentRels(todo[i].T, todo[i].ID, add)
		}
	}
	return res
}
func (q *Query) recurse(in string) (Set, string) {
	set := q.sets[in]
	var r Set
	switch {
	case q.try(">>"):
		r = q.down(set, true)
	case q.try(">"):
		r = q.down(set, false)
	case q.try("<<"):
		r = q.up(set, true)
	case q.try("<"):
		r = q.up(set, false)
	}
	return r, q.into()
}
func isArea(o *Obj) bool {
	switch o.T {
	case WAY:
		return len(o.Refs) > 3 && o.Refs[0] == o.Refs[len(o.Refs)-1]
	case REL:
		t := o.Get("type")
		return t == "multipolygon" || t == "boundary"
	}
	return false
}
func areaKey(o *Obj) uint64 { return okey(AREA, o.ID) | uint64(o.T) }
func (q *Query) toArea(in string) (Set, string) {
	r := Set{}
	for _, o := range q.sets[in] {
		if isArea(o) {
			r[areaKey(o)] = o
		}
	}
	return r, q.into()
}
func (q *Query) isIn(in string) (Set, string) {
	var pts []Pt
	if q.try("(") {
		la := q.num()
		q.need(",")
		pts = []Pt{mkPt(la, q.num())}
		q.need(")")
	} else {
		for _, o := range q.sets[in] {
			if o.T == NODE {
				pts = append(pts, o.Pt)
			}
		}
	}
	r := Set{}
	for _, p := range pts {
		b := Box{p.Lat, p.Lon, p.Lat, p.Lon}
		q.err(q.s.Scan(q.scan(6, &b, nil), func(h *Hit) bool {
			if o := h.Obj(); len(o.Tags) > 0 && isArea(o) {
				if a := q.s.poly(o); a != nil && a.has(p) {
					r[areaKey(o)] = o
				}
			}
			return true
		}))
	}
	return r, q.into()
}
func (q *Query) err(e error) {
	if e != nil {
		if e == errTimeout || e == errTooBig {
			panic(e)
		}
		q.fail("%v", e)
	}
}
func (q *Query) scan(types uint8, b *Box, f []*Filter) *Scan {
	return &Scan{Types: types, Box: b, Filters: f, Past: q.past, Deadline: q.deadline}
}

type region struct {
	box  Box
	test func(*Obj) bool // nil = stačí bbox
}

func (q *Query) query(w string) (Set, string) {
	types := map[string]uint8{"node": 1, "way": 2, "rel": 4, "relation": 4, "nwr": 7, "nw": 3, "nr": 5, "wr": 6, "area": 6}[w]
	area := w == "area"
	var inputs []Set
	for q.try(".") {
		inputs = append(inputs, q.sets[q.word()])
	}
	var fs []*Filter
	var ids []int64
	var tests []func(*Obj) bool
	var regs [][]region
	var texts []string
	var quick []func([]byte) bool
	hasIDs := false
	for {
		if q.try("[") {
			fs = append(fs, q.filter())
			continue
		}
		if !q.try("(") {
			break
		}
		q.ws()
		c := q.src[min(q.p, len(q.src)-1)]
		if c >= '0' && c <= '9' || c == '-' || c == '+' { // bbox nebo ID
			save := q.p
			q.num()
			if q.try(",") {
				q.p = save
				regs = append(regs, []region{q.boxRegion(*q.box())})
			} else {
				q.p = save
				hasIDs = true
				ids = append(ids, q.int())
			}
			q.need(")")
			continue
		}
		switch k := q.word(); k {
		case "id":
			hasIDs = true
			q.need(":")
			for ids = append(ids, q.int()); q.try(","); {
				ids = append(ids, q.int())
			}
		case "bbox":
			if q.bbox == nil {
				q.fail("(bbox) potřebuje nastavení [bbox:...]")
			}
			regs = append(regs, []region{q.boxRegion(*q.bbox)})
		case "around":
			regs = append(regs, q.around())
		case "poly":
			q.need(":")
			f := strings.Fields(strings.ReplaceAll(q.str(), ",", " "))
			var l []Pt
			for i := 0; i+1 < len(f); i += 2 {
				a, e1 := strconv.ParseFloat(f[i], 64)
				b, e2 := strconv.ParseFloat(f[i+1], 64)
				if e1 != nil || e2 != nil {
					q.fail("poly má mít dvojice šířka délka")
				}
				l = append(l, mkPt(a, b))
			}
			if len(l) < 3 {
				q.fail("poly potřebuje aspoň tři body")
			}
			p := newPoly([][]Pt{append(l, l[0])})
			regs = append(regs, []region{q.polyRegion(p)})
		case "area", "pivot":
			pivot := k == "pivot"
			in := q.sets["_"]
			if q.try(".") {
				in = q.sets[q.word()]
			} else if q.try(":") {
				id := q.int()
				in = Set{}
				var o *Obj
				if id >= areaRel {
					o = q.get(REL, id-areaRel)
				} else if id >= areaWay {
					o = q.get(WAY, id-areaWay)
				}
				if o != nil {
					in[areaKey(o)] = o
				}
			}
			r := []region{}
			for k, o := range in {
				if k>>62 != uint64(AREA) {
					continue
				}
				if pivot {
					key := o.Key()
					r = append(r, region{o.Box, func(x *Obj) bool { return x.Key() == key }})
				} else if p := q.s.poly(o); p != nil {
					r = append(r, q.polyRegion(p))
				}
			}
			regs = append(regs, r)
		case "w", "n", "r", "bn", "bw", "br":
			in, role, any := "_", "", true
			if q.try(".") {
				in = q.word()
			}
			if q.try(":") {
				role, any = q.str(), false
			}
			inputs = append(inputs, q.linked(q.sets[in], k, role, any))
		case "newer":
			q.need(":")
			t := q.time()
			tests = append(tests, func(o *Obj) bool { return o.TS > t })
			quick = append(quick, func(b []byte) bool { ts, _ := rawMeta(b); return ts > t })
		case "changed":
			a, b := int64(0), int64(math.MaxInt64)
			if q.try(":") {
				a = q.time()
				if q.try(",") {
					b = q.time()
				}
			}
			m := map[uint64]bool{}
			q.s.hist.each(q.s.hist.after(a), func(e HEntry) bool {
				if e.Act != 255 && e.Time <= b {
					m[e.Key] = true
				}
				return e.Time <= b
			})
			tests = append(tests, func(o *Obj) bool { return m[o.Key()] || o.TS > a && o.TS <= b })
		case "if":
			q.need(":")
			at := q.p
			q.cur = nil
			q.skipExpr()
			tests = append(tests, func(o *Obj) bool {
				back := q.p
				q.p = at
				v := truth(q.evalTop(o))
				q.p = back
				return v
			})
		case "open":
			q.need(":")
			t, err := time.ParseInLocation("2006-01-02T15:04", q.str(), zonePrague)
			if err != nil {
				q.fail("open čeká místní čas, například (open:\"2026-12-24T10:00\")")
			}
			fs = append(fs, &Filter{K: "opening_hours"})
			tests = append(tests, func(o *Obj) bool { v, ok := openAt(o.Get("opening_hours"), t); return ok && v })
		case "text":
			q.need(":")
			texts = append(texts, tokens(q.str())...)
		case "reach":
			regs = append(regs, q.reach())
		case "user", "uid":
			q.need(":")
			names, uids := map[string]bool{}, map[int64]bool{}
			for {
				if k == "uid" {
					uids[q.int()] = true
				} else {
					names[q.str()] = true
				}
				if !q.try(",") {
					break
				}
			}
			cs := q.s.changesets(names, uids)
			if cs == nil {
				q.fail("jména autorů se ještě připravují, zkus to za pár minut")
			}
			tests = append(tests, func(o *Obj) bool { return cs[o.CS] })
			quick = append(quick, func(b []byte) bool { _, c := rawMeta(b); return cs[c] })
		default:
			q.fail("filtr „(%s…)“ neznám", k)
		}
		q.need(")")
	}
	if q.bbox != nil && len(regs) == 0 && !hasIDs && len(inputs) == 0 && !area {
		regs = append(regs, []region{q.boxRegion(*q.bbox)})
	}
	res := Set{}
	for _, f := range fs {
		q.err(f.compile(q.s.seg))
	}
	add := func(o *Obj, checkTags bool) bool {
		if types>>o.T&1 == 0 || checkTags && !matchAll(fs, o) || area && !isArea(o) {
			return true
		}
		for _, in := range inputs {
			if _, ok := in[o.Key()]; !ok {
				return true
			}
		}
		for _, t := range tests {
			if !t(o) {
				return true
			}
		}
		if area {
			res[areaKey(o)] = o
		} else {
			res[o.Key()] = o
		}
		if len(res) > q.maxObj {
			panic(errTooBig)
		}
		return true
	}
	inAll := func(o *Obj, from int) bool {
		for _, rs := range regs[from:] {
			if !slices.ContainsFunc(rs, func(r region) bool { return r.box.hit(o.Box) && (r.test == nil || r.test(o)) }) {
				return false
			}
		}
		return true
	}
	var raw func([]byte) bool
	if len(quick) > 0 {
		raw = func(b []byte) bool {
			for _, f := range quick {
				if !f(b) {
					return false
				}
			}
			return true
		}
	}
	var terms []uint64
	for _, t := range texts {
		terms = append(terms, term("n", t))
	}
	switch {
	case hasIDs:
		for _, id := range ids {
			if area {
				t := REL
				if id >= areaRel {
					id -= areaRel
				} else {
					t, id = WAY, id-areaWay
				}
				if o := q.get(t, id); o != nil && inAll(o, 0) {
					add(o, true)
				}
				continue
			}
			for t := NODE; t <= REL; t++ {
				if types>>t&1 == 1 {
					if o := q.get(t, id); o != nil && inAll(o, 0) {
						add(o, true)
					}
				}
			}
		}
	case len(inputs) > 0 && len(texts) == 0:
		best := inputs[0]
		for _, s := range inputs {
			if len(s) < len(best) {
				best = s
			}
		}
		for k, o := range best {
			if k>>62 != uint64(AREA) && inAll(o, 0) {
				add(o, true)
			} else if area && k>>62 == uint64(AREA) && matchAll(fs, o) && inAll(o, 0) {
				res[k] = o
			}
		}
	case len(regs) > 0:
		// Nejmenší sada výřezů řídí průchod, ostatní jen ověřují.
		sort.SliceStable(regs, func(i, j int) bool { return span(regs[i]) < span(regs[j]) })
		bare := types&1 == 1 && len(fs) == 0 && len(texts) == 0
		for _, g := range regs[0] {
			if g.box.empty() {
				continue
			}
			b := g.box
			sc := q.scan(types, &b, fs)
			if bare {
				sc.Types |= 2
			}
			sc.Terms = terms
			if !bare {
				sc.Raw = raw
			}
			q.err(q.s.Scan(sc, func(h *Hit) bool {
				o := h.Obj()
				if bare && o.T == WAY { // netagované uzly se čtou z geometrie cest
					for i, p := range o.Pts {
						if b.has(p) {
							if _, ok := res[okey(NODE, o.Refs[i])]; !ok {
								n := &Obj{ID: o.Refs[i], Pt: p}
								n.fixBox()
								if (g.test == nil || g.test(n)) && inAll(n, 1) && q.s.Get(NODE, n.ID) == nil {
									add(n, false)
								}
							}
						}
					}
				}
				if (g.test == nil || g.test(o)) && inAll(o, 1) {
					add(o, false)
				}
				return true
			}))
			q.examined += sc.Examined
		}
	default:
		if len(terms) == 0 && raw == nil && !slices.ContainsFunc(fs, func(f *Filter) bool { return !f.negative() && f.KeyRe == nil }) {
			q.fail("dotaz nemá žádné omezení, přidej tag nebo oblast")
		}
		sc := q.scan(types, nil, fs)
		sc.Terms, sc.Raw = terms, raw
		q.err(q.s.Scan(sc, func(h *Hit) bool { return add(h.Obj(), false) }))
		q.examined += sc.Examined
	}
	return res, q.into()
}
func span(r []region) (a float64) {
	for _, x := range r {
		a += (float64(x.box.N) - float64(x.box.S) + 1e4) * (float64(x.box.E) - float64(x.box.W) + 1e4)
	}
	return
}
func (q *Query) filter() *Filter {
	f := &Filter{}
	if q.try("~") {
		re, err := regexp.Compile(q.str())
		if err != nil {
			q.fail("neplatný regulární výraz pro klíč")
		}
		f.KeyRe = re
		q.need("~")
		f.Op, f.V = "~", q.str()
		f.Fold = q.try(",") && q.word() == "i"
		q.need("]")
		return f
	}
	not := q.try("!")
	f.K = q.str()
	switch {
	case not:
		f.Op = "!"
	case q.try("!="):
		f.Op, f.V = "!=", q.str()
	case q.try("!~"):
		f.Op, f.V = "!~", q.str()
	case q.try("="):
		f.Op, f.V = "=", q.str()
	case q.try("~"):
		f.Op, f.V = "~", q.str()
	}
	if f.Op == "~" || f.Op == "!~" {
		f.Fold = q.try(",") && q.word() == "i"
	}
	q.need("]")
	return f
}
func (q *Query) geom(o *Obj) [][]Pt {
	if o.T == REL {
		var out [][]Pt
		for _, m := range o.Mem {
			if x := q.member(m); x != nil && m.T != REL {
				if m.T == NODE {
					out = append(out, []Pt{x.Pt})
				} else {
					out = append(out, x.Pts)
				}
			}
		}
		return out
	}
	return q.s.lines(o)
}
func (q *Query) member(m Member) *Obj { return q.get(m.T, m.ID) }
func (q *Query) boxRegion(b Box) region {
	p := newPoly([][]Pt{{{b.S, b.W}, {b.S, b.E}, {b.N, b.E}, {b.N, b.W}, {b.S, b.W}}})
	return region{b, func(o *Obj) bool {
		if o.T == REL && !slices.ContainsFunc(o.Mem, func(m Member) bool { return m.T != REL }) {
			return false // relace složená jen z relací vlastní geometrii nemá, stejně to bere Overpass
		}
		return o.T == NODE || b.covers(o.Box) || p == nil || q.touches(p, o)
	}}
}
func (q *Query) touches(p *Poly, o *Obj) bool {
	if o.T == NODE {
		return p.has(o.Pt)
	}
	for _, l := range q.geom(o) {
		if len(l) == 1 && p.has(l[0]) || len(l) > 1 && p.hitLine(l) {
			return true
		}
	}
	return false
}
func (q *Query) polyRegion(p *Poly) region {
	return region{p.Box, func(o *Obj) bool { return q.touches(p, o) }}
}
func (q *Query) around() []region {
	in := q.sets["_"]
	if q.try(".") {
		in = q.sets[q.word()]
	}
	q.need(":")
	r := q.num()
	if r < 0 || r > 200000 {
		q.fail("poloměr má být 0 až 200000 metrů")
	}
	var lines [][]Pt
	if q.try(",") {
		var l []Pt
		for {
			a := q.num()
			q.need(",")
			l = append(l, mkPt(a, q.num()))
			if !q.try(",") {
				break
			}
		}
		lines = [][]Pt{l}
	} else {
		for _, o := range in {
			lines = append(lines, q.geom(o)...)
		}
	}
	var out []region
	for _, l := range lines {
		// Dlouhá čára se rozdělí na úseky, aby se neprohledával celý její obdélník.
		for i := 0; i < len(l); {
			b, j := emptyBox(), i
			for ; j < len(l) && (j-i < 2 || j-i < 32 && boxSpan(b) < max(r, 500)); j++ {
				b.add(l[j])
			}
			seg := l[i:j]
			if !b.empty() {
				g := boxAround(b, r)
				out = append(out, region{g, func(o *Obj) bool {
					for _, m := range q.geom(o) {
						if near(m, seg, r) {
							return true
						}
					}
					return false
				}})
			}
			if j >= len(l) {
				break
			}
			i = j - 1
		}
	}
	if out == nil {
		out = []region{}
	}
	return out
}
func boxSpan(b Box) float64 {
	if b.empty() {
		return 0
	}
	return distM(Pt{b.S, b.W}, Pt{b.N, b.E})
}
func near(a, b []Pt, r float64) bool {
	bb := emptyBox()
	for _, p := range b {
		bb.add(p)
	}
	bb = boxAround(bb, r)
	for i, p := range a {
		if p.Lat == noCoord {
			continue
		}
		if bb.has(p) && lineDist(p, b) <= r {
			return true
		}
		if i > 0 && a[i-1].Lat != noCoord {
			x := emptyBox()
			x.add(p)
			x.add(a[i-1])
			if !x.hit(bb) {
				continue
			}
			for j, t := range b {
				if t.Lat == noCoord {
					continue
				}
				if d, _ := segDist(t, a[i-1], p); d <= r || j > 0 && b[j-1].Lat != noCoord && segCross(a[i-1], p, b[j-1], t) {
					return true
				}
			}
		}
	}
	return false
}

// linked: (w) uzly cest, (r:"role") členové relací, (bn)/(bw)/(br) nadřazené objekty.
func (q *Query) linked(in Set, k, role string, any bool) Set {
	res := Set{}
	for _, o := range in {
		q.check()
		switch k {
		case "w":
			if o.T == WAY {
				for i, r := range o.Refs {
					n := q.get(NODE, r)
					if n == nil && o.Pts[i].Lat != noCoord {
						n = &Obj{ID: r, Pt: o.Pts[i]}
						n.fixBox()
					}
					if n != nil {
						q.put(res, n)
					}
				}
			}
		case "r":
			if o.T == REL {
				for _, m := range o.Mem {
					if any || m.Role == role {
						if x := q.member(m); x != nil {
							q.put(res, x)
						}
					}
				}
			}
		default:
			t := map[string]uint8{"bn": NODE, "n": NODE, "bw": WAY, "br": REL}[k]
			if o.T != t {
				continue
			}
			if t == NODE {
				q.s.parentWays(o.ID, o.Pt, func(w *Obj) { q.put(res, w) })
			}
			q.s.parentRels(t, o.ID, func(r *Obj) {
				if any || slices.ContainsFunc(r.Mem, func(m Member) bool { return m.T == t && m.ID == o.ID && m.Role == role }) {
					q.put(res, r)
				}
			})
		}
	}
	return res
}

func sorted(set Set, qt bool) []*Obj {
	out := make([]*Obj, 0, len(set))
	for _, o := range set {
		out = append(out, o)
	}
	if !qt {
		slices.SortFunc(out, func(a, b *Obj) int {
			if x, y := a.Key(), b.Key(); x < y {
				return -1
			} else if x > y {
				return 1
			}
			return 0
		})
	}
	return out
}
func (q *Query) output(set Set) {
	m, limit, qt, count := OutMode{Tags: true, Refs: true, Full: true}, -1, false, false
	for {
		q.ws()
		if q.p < len(q.src) && q.src[q.p] == '(' { // výřez geometrie přijmeme, ale nekrátíme podle něj
			q.need("(")
			q.box()
			q.need(")")
			continue
		}
		save := q.p
		w := q.word()
		if w == "" {
			break
		}
		switch w {
		case "ids":
			m.Tags, m.Refs, m.Full = false, false, false
		case "skel":
			m.Tags = false
		case "body", "asc":
		case "tags":
			m.Refs, m.Full = false, false
		case "meta":
			m.Meta = true
		case "geom":
			m.Geom = true
		case "center":
			m.Center = true
		case "bb":
			m.BB = true
		case "qt":
			qt = true
		case "count":
			count = true
		default:
			n, err := strconv.Atoi(w)
			if err != nil {
				q.p = save
				q.fail("výstup „%s“ neznám", w)
			}
			limit = n
		}
	}
	if count {
		var n [4]int
		for k, o := range set {
			n[0]++
			if k>>62 != uint64(AREA) {
				n[1+int(o.T)]++
			}
		}
		q.out.Count(n)
		return
	}
	for i, o := range sorted(set, qt) {
		if i == limit {
			break
		}
		if i&1023 == 0 {
			q.check()
		}
		q.out.Obj(o, m, q)
	}
}
