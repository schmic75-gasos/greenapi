package main

import (
	"math"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

// Výrazy pro (if: ...) a if(...). Hodnota je text nebo číslo, jako v Overpass QL.
func truth(v any) bool {
	switch x := v.(type) {
	case float64:
		return x != 0
	case string:
		return x != "" && x != "0"
	}
	return false
}
func toNum(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}
func toStr(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	s, _ := v.(string)
	return s
}
func b2f(b bool) any {
	if b {
		return 1.0
	}
	return 0.0
}
func (q *Query) skipExpr() {
	for d := 0; ; {
		q.ws()
		if q.p >= len(q.src) {
			q.fail("neukončený výraz")
		}
		switch q.src[q.p] {
		case '"', '\'':
			q.str()
			continue
		case '(':
			d++
		case ')':
			if d == 0 {
				return
			}
			d--
		}
		q.p++
	}
}
func (q *Query) evalTop(o *Obj) any {
	old := q.cur
	q.cur = o
	v := q.ternary()
	q.cur = old
	return v
}
func (q *Query) ternary() any {
	c := q.binary(0)
	if q.try("?") {
		a := q.ternary()
		q.need(":")
		b := q.ternary()
		if truth(c) {
			return a
		}
		return b
	}
	return c
}

var levels = [][]string{{"||"}, {"&&"}, {"==", "!="}, {"<=", ">=", "<", ">"}, {"+", "-"}, {"*", "/"}}

func (q *Query) binary(l int) any {
	if l == len(levels) {
		return q.unary()
	}
	a := q.binary(l + 1)
next:
	for {
		for _, op := range levels[l] {
			if q.try(op) {
				a = binop(op, a, q.binary(l+1))
				continue next
			}
		}
		return a
	}
}
func binop(op string, a, b any) any {
	switch op {
	case "||":
		return b2f(truth(a) || truth(b))
	case "&&":
		return b2f(truth(a) && truth(b))
	}
	x, ok1 := toNum(a)
	y, ok2 := toNum(b)
	if ok1 && ok2 {
		switch op {
		case "==":
			return b2f(x == y)
		case "!=":
			return b2f(x != y)
		case "<":
			return b2f(x < y)
		case ">":
			return b2f(x > y)
		case "<=":
			return b2f(x <= y)
		case ">=":
			return b2f(x >= y)
		case "+":
			return x + y
		case "-":
			return x - y
		case "*":
			return x * y
		case "/":
			return x / y
		}
	}
	s, t := toStr(a), toStr(b)
	switch op {
	case "==":
		return b2f(s == t)
	case "!=":
		return b2f(s != t)
	case "<":
		return b2f(s != "" && t != "" && s < t)
	case ">":
		return b2f(s != "" && t != "" && s > t)
	case "<=":
		return b2f(s != "" && t != "" && s <= t)
	case ">=":
		return b2f(s != "" && t != "" && s >= t)
	case "+":
		return s + t
	}
	return math.NaN()
}
func (q *Query) unary() any {
	if q.try("!") {
		return b2f(!truth(q.unary()))
	}
	if q.try("-") {
		f, _ := toNum(q.unary())
		return -f
	}
	if q.try("(") {
		v := q.ternary()
		q.need(")")
		return v
	}
	q.ws()
	if q.p >= len(q.src) {
		q.fail("neukončený výraz")
	}
	if c := q.src[q.p]; c == '"' || c == '\'' {
		return q.str()
	} else if c >= '0' && c <= '9' || c == '.' {
		return q.num()
	}
	w := q.word()
	if w == "t" && q.try("[") {
		k := q.str()
		q.need("]")
		if q.cur == nil {
			return ""
		}
		return q.cur.Get(k)
	}
	// .sada.count(nodes) se zapisuje jako sada.count(nodes)
	set := "_"
	if q.try(".") {
		set, w = w, q.word()
	}
	if w == "val" {
		return q.vals[set]
	}
	q.need("(")
	if v, ok := q.aggregate(set, w); ok {
		return v
	}
	if w == "count" {
		k := q.word()
		q.need(")")
		n := 0
		for key, o := range q.sets[set] {
			isA := key>>62 == uint64(AREA)
			if k == "nwr" && !isA || k == "areas" && isA || !isA && (k == "nodes" && o.T == NODE || k == "ways" && o.T == WAY || k == "relations" && o.T == REL) {
				n++
			}
		}
		return float64(n)
	}
	var args []any
	for !q.try(")") {
		args = append(args, q.ternary())
		q.try(",")
	}
	arg := func(i int) any {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	switch w {
	case "number":
		if f, ok := toNum(arg(0)); ok {
			return f
		}
		return math.NaN()
	case "is_number":
		_, ok := toNum(arg(0))
		return b2f(ok)
	case "abs":
		f, _ := toNum(arg(0))
		return math.Abs(f)
	case "date":
		if t, ok := parseTime(toStr(arg(0))); ok {
			return float64(t)
		}
		return math.NaN()
	case "strlen":
		return float64(len([]rune(toStr(arg(0)))))
	}
	o := q.cur
	if o == nil {
		o = &Obj{}
	}
	switch w {
	case "id":
		return float64(o.ID)
	case "user":
		n, _ := authorOf(o.CS)
		return n
	case "uid":
		if _, id := authorOf(o.CS); id > 0 {
			return float64(id)
		}
		return ""
	case "keys":
		var l []string
		for _, t := range o.Tags {
			l = append(l, t.K)
		}
		return strings.Join(l, ";")
	case "geom":
		return geomVal(q.geom(o))
	case "center", "hull":
		g, ok := arg(0).(geomVal)
		if !ok {
			g = geomVal(q.geom(o))
		}
		if w == "hull" {
			return hull(g)
		}
		b := emptyBox()
		for _, l := range g {
			for _, p := range l {
				b.add(p)
			}
		}
		if b.empty() {
			return geomVal{}
		}
		return geomVal{{b.center()}}
	case "type":
		return o.kind()
	case "version":
		return float64(o.Ver)
	case "timestamp":
		return iso(o.TS)
	case "changeset":
		return float64(o.CS)
	case "is_tag":
		return b2f(o.matchKey(toStr(arg(0))))
	case "is_closed":
		return b2f(o.T == WAY && len(o.Refs) > 1 && o.Refs[0] == o.Refs[len(o.Refs)-1])
	case "count_tags":
		return float64(len(o.Tags))
	case "count_members":
		return float64(len(o.Refs) + len(o.Mem))
	case "lat":
		return float64(o.Box.center().Lat) / 1e7
	case "lon":
		return float64(o.Box.center().Lon) / 1e7
	case "length":
		d := 0.0
		for _, l := range q.geom(o) {
			d += lineLen(l)
		}
		return d
	case "area": // metry čtvereční, rozšíření proti Overpassu
		a := 0.0
		for _, r := range rings(q.geom(o)) {
			a += math.Abs(ringArea(r))
		}
		return a * mPerUnit * mPerUnit * cosLat(o.Box.center().Lat)
	}
	q.fail("funkci „%s()“ neznám", w)
	return nil
}
func (o *Obj) matchKey(k string) bool {
	for _, t := range o.Tags {
		if t.K == k {
			return true
		}
	}
	return false
}
func lineLen(l []Pt) (d float64) {
	for i := 1; i < len(l); i++ {
		if l[i].Lat != noCoord && l[i-1].Lat != noCoord {
			d += distM(l[i-1], l[i])
		}
	}
	return
}

// ---- Otevírací doba. Vrací (otevřeno, rozumím zápisu). Neznámý zápis se nikdy nevydává za otevřeno.
var zonePrague = func() *time.Location {
	l, err := time.LoadLocation("Europe/Prague")
	must(err)
	return l
}()
var ohDays = map[string]int{"mo": 0, "tu": 1, "we": 2, "th": 3, "fr": 4, "sa": 5, "su": 6}
var ohMonths = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}

func easter(y int) time.Time {
	a, b, c := y%19, y/100, y%100
	h := (19*a + b - b/4 - (b-(b+8)/25+1)/3 + 15) % 30
	l := (32 + 2*(b%4) + 2*(c/4) - h - c%4) % 7
	m := (a + 11*h + 22*l) / 451
	k := h + l - 7*m + 114
	return time.Date(y, time.Month(k/31), k%31+1, 0, 0, 0, 0, zonePrague)
}
func czHoliday(t time.Time) bool {
	switch int(t.Month())*100 + t.Day() {
	case 101, 501, 508, 705, 706, 928, 1028, 1117, 1224, 1225, 1226:
		return true
	}
	e := easter(t.Year())
	return t.YearDay() == e.YearDay()-2 || t.YearDay() == e.YearDay()+1
}
func openAt(oh string, t time.Time) (bool, bool) {
	oh = strings.ToLower(strings.TrimSpace(oh))
	if oh == "" {
		return false, false
	}
	// Pravidla platí odspodu: pozdější přepisuje dřívější. Po půlnoci rozhoduje i předchozí den.
	day := func(t time.Time) ([][2]int, bool) {
		var cur [][2]int
		for _, rule := range strings.Split(oh, ";") {
			rule = strings.TrimSpace(rule)
			if rule == "" {
				continue
			}
			sp, match, ok := ohRule(rule, t)
			if !ok {
				return nil, false
			}
			if match {
				cur = sp
			}
		}
		return cur, true
	}
	now := t.Hour()*60 + t.Minute()
	a, ok := day(t)
	b, ok2 := day(t.AddDate(0, 0, -1))
	if !ok || !ok2 {
		return false, false
	}
	for _, s := range a {
		if now >= s[0] && now < s[1] {
			return true, true
		}
	}
	for _, s := range b {
		if now+1440 >= s[0] && now+1440 < s[1] {
			return true, true
		}
	}
	return false, true
}
func ohRule(r string, t time.Time) (spans [][2]int, match, ok bool) {
	if r == "24/7" {
		return [][2]int{{0, 1440}}, true, true
	}
	match = true
	wd := (int(t.Weekday()) + 6) % 7
	closed := false
	days, dayHit, ph := false, false, czHoliday(t)
	for _, tok := range strings.Fields(strings.ReplaceAll(strings.ReplaceAll(r, ", ", ","), " - ", "-")) {
		tok = strings.TrimSuffix(strings.TrimSuffix(tok, ","), ":")
		switch {
		case tok == "off" || tok == "closed":
			closed = true
		case tok == "open":
		case tok[0] >= '0' && tok[0] <= '9':
			for _, p := range strings.Split(tok, ",") {
				a, b, f := strings.Cut(strings.TrimSuffix(p, "+"), "-")
				x, o1 := ohTime(a)
				y, o2 := ohTime(b)
				if !f || !o1 || !o2 {
					return nil, false, false
				}
				if y <= x {
					y += 1440
				}
				spans = append(spans, [2]int{x, y})
			}
		case len(tok) >= 3 && ohMonths[tok[:3]] > 0:
			hit := false
			for _, p := range strings.Split(tok, ",") {
				a, b, f := strings.Cut(p, "-")
				x, y := ohMonths[a], ohMonths[b]
				if !f {
					y = x
				}
				if x == 0 || y == 0 {
					return nil, false, false
				}
				m := int(t.Month())
				hit = hit || x <= y && m >= x && m <= y || x > y && (m >= x || m <= y)
			}
			match = match && hit
		default:
			days = true
			for _, p := range strings.Split(tok, ",") {
				if p == "ph" {
					dayHit = dayHit || ph
					continue
				}
				a, b, f := strings.Cut(p, "-")
				x, o1 := ohDays[a]
				y, o2 := ohDays[b]
				if !f {
					y, o2 = x, o1
				}
				if !o1 || !o2 {
					return nil, false, false
				}
				dayHit = dayHit || x <= y && wd >= x && wd <= y || x > y && (wd >= x || wd <= y)
			}
		}
	}
	if days && !dayHit {
		match = false
	}
	if closed {
		return nil, match, true
	}
	if spans == nil {
		spans = [][2]int{{0, 1440}}
	}
	return spans, match, true
}
func ohTime(s string) (int, bool) {
	h, m, f := strings.Cut(s, ":")
	a, e1 := strconv.Atoi(h)
	b, e2 := strconv.Atoi(m)
	return a*60 + b, f && e1 == nil && e2 == nil && a >= 0 && a <= 48 && b >= 0 && b < 60
}
