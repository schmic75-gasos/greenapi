package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---- Chyby: česká zpráva zůstává v poli error kvůli starším klientům, k ní strojový kód,
// název chybného parametru a anglická věta.

var errEN = map[string]string{
	"invalid_param":      "Invalid or missing parameter.",
	"bad_request":        "Invalid request.",
	"not_found":          "Not found.",
	"no_route":           "No route was found between the points.",
	"no_road":            "A point is too far from any usable road or path.",
	"method_not_allowed": "Use GET or POST.",
	"too_large":          "The request or its result is too large. Narrow the area or add a filter.",
	"rate_limited":       "Too many requests. Wait for the time in Retry-After.",
	"busy":               "The server is busy. Retry shortly.",
	"not_ready":          "Data is still loading. Retry in a few minutes.",
	"timeout":            "The query took too long.",
	"internal":           "Internal server error.",
	"unauthorized":       "Unknown or disabled API key.",
}

type apiErr struct {
	code  int
	msg   string
	param string // chybný parametr, je-li známý
	kind  string // strojový kód, jinak se odvodí ze stavu
}

func (e apiErr) Error() string     { return e.msg }
func bad(f string, a ...any) error { return apiErr{code: 400, msg: fmt.Sprintf(f, a...)} }
func badParam(param, f string, a ...any) error {
	return apiErr{code: 400, msg: fmt.Sprintf(f, a...), param: param, kind: "invalid_param"}
}
func notReady(msg string) error { return apiErr{code: 503, msg: msg, kind: "not_ready"} }

// errBody složí tělo chybové odpovědi. known = parametry dané adresy, given = co klient poslal.
func errBody(code int, kind, msg, param string, known []string, given []string) map[string]any {
	if kind == "" {
		kind = map[int]string{400: "bad_request", 401: "unauthorized", 404: "not_found", 405: "method_not_allowed", 413: "too_large", 429: "rate_limited", 503: "busy", 504: "timeout", 500: "internal"}[code]
		if kind == "" {
			kind = "bad_request"
		}
	}
	if param == "" && code == 400 && len(known) > 0 { // „bbox má tvar…“: zpráva začíná názvem parametru
		if w, _, _ := strings.Cut(msg, " "); slices.Contains(known, w) {
			param = w
		}
		if param == "" {
			for _, k := range known {
				if strings.Contains(msg, " "+k+" ") || strings.HasSuffix(msg, " "+k) || strings.Contains(msg, " "+k+",") {
					param = k
					break
				}
			}
		}
	}
	if kind == "bad_request" && param != "" {
		kind = "invalid_param"
	}
	out := map[string]any{"error": msg, "status": code, "code": kind}
	en := errEN[kind]
	if param != "" {
		out["param"] = param
		en = fmt.Sprintf("Invalid or missing parameter %q.", param)
	}
	out["message_en"] = en
	if code == 400 && len(known) > 0 {
		if h := paramHint(known, given); h != "" {
			out["hint"] = h
		}
	}
	return out
}

// paramHint upozorní na neznámé parametry a nabídne nejpodobnější známý.
func paramHint(known, given []string) string {
	var parts []string
	for _, g := range given {
		if slices.Contains(known, g) || ignoredParam[g] {
			continue
		}
		best, bd := "", 3
		for _, k := range known {
			if d := editDist(strings.ToLower(g), k, 2); d < bd || d == bd && strings.HasPrefix(k, g) {
				best, bd = k, d
			}
			if best == "" && (strings.HasPrefix(k, g) || strings.HasPrefix(g, k)) {
				best = k
			}
		}
		if best != "" {
			parts = append(parts, fmt.Sprintf("neznámý parametr %s, nemyslel jsi %s?", g, best))
		} else {
			parts = append(parts, fmt.Sprintf("neznámý parametr %s", g))
		}
	}
	return strings.Join(parts, "; ")
}

// Parametry, které nejsou v popisu jednotlivých adres, ale server je zná všude.
var ignoredParam = map[string]bool{"key": true, "api_key": true, "format": true, "callback": true, "_": true}

// ---- Přezdívky parametrů: obvyklé názvy z jiných API se přepíšou na naše.
func applyAliases(path string, p Params) {
	move := func(from, to string) {
		if p.Get(to) == "" && p.Get(from) != "" {
			p.Set(to, p.Get(from))
			p.Del(from)
		}
	}
	move("lng", "lon")
	move("latitude", "lat")
	move("longitude", "lon")
	switch path {
	case "/v1/near", "/v1/along":
		move("tag", "tags")
		move("filter", "tags")
	case "/v1/search", "/v1/suggest", "/v1/ask":
		move("query", "q")
		move("text", "q")
	}
	switch path {
	case "/v1/route", "/v1/along", "/v1/elevation":
		if p.Get("points") == "" && p.Get("from") != "" && p.Get("to") != "" {
			l := []string{p.Get("from")}
			if v := p.Get("via"); v != "" {
				l = append(l, v)
			}
			p.Set("points", strings.Join(append(l, p.Get("to")), ";"))
			p.Del("from")
			p.Del("to")
			p.Del("via")
		}
	}
}

// knownParams: z popisu API, aby nápověda věděla, co která adresa bere.
var knownParams = sync.OnceValue(func() map[string][]string {
	m := map[string][]string{}
	for _, d := range apiDocs() {
		var l []string
		for _, x := range d.Params {
			l = append(l, x[0])
		}
		m[d.Path] = l
	}
	return m
})

func paramsFor(r *http.Request) []string {
	if r.Pattern != "" {
		if _, pat, ok := strings.Cut(r.Pattern, " "); ok {
			return knownParams()[pat]
		}
		if l, ok := knownParams()[r.Pattern]; ok {
			return l
		}
	}
	return knownParams()[r.URL.Path]
}

// ---- API klíče: nepovinné. Bez klíče platí limit na adresu IP, s klíčem limit klíče.
// V souboru jsou jen otisky klíčů, samotný klíč se ukáže jednou při vytvoření.

type apiKey struct {
	Hash     string  `json:"key_sha256"`
	Name     string  `json:"name"`
	PerMin   float64 `json:"per_min"`
	Disabled bool    `json:"disabled,omitempty"`
	Created  string  `json:"created,omitempty"`
}
type keyRing struct {
	path    string
	mu      sync.RWMutex
	byHash  map[string]*apiKey
	mod     time.Time
	checked atomic.Int64
	usageMu sync.Mutex
	usage   map[string]map[string]*keyUse // jméno → den → počty
	dirty   bool
}
type keyUse struct {
	Requests int64   `json:"requests"`
	Cost     float64 `json:"cost"`
	Limited  int64   `json:"limited"`
}

func hashKey(k string) string { s := sha256.Sum256([]byte(k)); return hex.EncodeToString(s[:]) }

func openKeys(dir string) *keyRing {
	kr := &keyRing{path: dir + "/keys.json", byHash: map[string]*apiKey{}, usage: map[string]map[string]*keyUse{}}
	kr.reload()
	if b, err := os.ReadFile(dir + "/usage.json"); err == nil {
		json.Unmarshal(b, &kr.usage)
	}
	return kr
}

// reload načte soubor znovu, jen když se změnil. Volá se nejvýš jednou za 15 s.
func (kr *keyRing) reload() {
	now := time.Now().Unix()
	if old := kr.checked.Load(); now-old < 15 && old != 0 || !kr.checked.CompareAndSwap(old, now) {
		return
	}
	st, err := os.Stat(kr.path)
	if err != nil {
		kr.mu.Lock()
		kr.byHash, kr.mod = map[string]*apiKey{}, time.Time{}
		kr.mu.Unlock()
		return
	}
	kr.mu.RLock()
	same := st.ModTime().Equal(kr.mod)
	kr.mu.RUnlock()
	if same {
		return
	}
	var l []*apiKey
	b, err := os.ReadFile(kr.path)
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	if err != nil {
		log.Printf("klíče: %v", err)
		return
	}
	m := map[string]*apiKey{}
	for _, k := range l {
		m[strings.ToLower(k.Hash)] = k
	}
	kr.mu.Lock()
	kr.byHash, kr.mod = m, st.ModTime()
	kr.mu.Unlock()
}
func (kr *keyRing) lookup(key string) *apiKey {
	kr.reload()
	kr.mu.RLock()
	defer kr.mu.RUnlock()
	return kr.byHash[hashKey(key)]
}
func (kr *keyRing) count(name string, cost float64, limited bool) {
	day := time.Now().In(zonePrague).Format("2006-01-02")
	kr.usageMu.Lock()
	defer kr.usageMu.Unlock()
	d := kr.usage[name]
	if d == nil {
		d = map[string]*keyUse{}
		kr.usage[name] = d
	}
	u := d[day]
	if u == nil {
		u = &keyUse{}
		d[day] = u
	}
	if limited {
		u.Limited++
	} else {
		u.Requests++
		u.Cost += cost
	}
	kr.dirty = true
}

// save zapíše počty a smaže dny starší než 90 dní.
func (kr *keyRing) save(dir string) {
	kr.usageMu.Lock()
	if !kr.dirty {
		kr.usageMu.Unlock()
		return
	}
	cut := time.Now().AddDate(0, 0, -90).Format("2006-01-02")
	for _, d := range kr.usage {
		for day := range d {
			if day < cut {
				delete(d, day)
			}
		}
	}
	b, err := json.Marshal(kr.usage)
	kr.dirty = false
	kr.usageMu.Unlock()
	if err == nil && os.WriteFile(dir+"/usage.json.new", b, 0o644) == nil {
		os.Rename(dir+"/usage.json.new", dir+"/usage.json")
	}
}
func (kr *keyRing) report(name string, days int) map[string]keyUse {
	kr.usageMu.Lock()
	defer kr.usageMu.Unlock()
	out := map[string]keyUse{}
	cut := time.Now().In(zonePrague).AddDate(0, 0, -days).Format("2006-01-02")
	for day, u := range kr.usage[name] {
		if day > cut {
			out[day] = *u
		}
	}
	return out
}

// requestKey najde klíč v hlavičce X-API-Key, v Authorization: Bearer nebo v parametru key.
func requestKey(r *http.Request, p Params) string {
	if v := r.Header.Get("X-API-Key"); v != "" {
		return strings.TrimSpace(v)
	}
	if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return strings.TrimSpace(v)
	}
	for _, k := range []string{"key", "api_key"} {
		if v := p.Get(k); v != "" {
			return v
		}
	}
	return ""
}

// keyCommand: greenapi key add|list|disable|enable|remove složka [jméno] [limit za minutu]
func keyCommand(args []string) {
	if len(args) < 2 {
		fmt.Println("použití: greenapi key add|list|disable|enable|remove složka_s_daty [jméno] [dotazů za minutu]")
		os.Exit(2)
	}
	cmd, dir := args[0], args[1]
	path := dir + "/keys.json"
	var l []*apiKey
	if b, err := os.ReadFile(path); err == nil {
		must(json.Unmarshal(b, &l))
	}
	write := func() {
		b, _ := json.MarshalIndent(l, "", "  ")
		must(os.WriteFile(path+".new", append(b, '\n'), 0o600))
		must(os.Rename(path+".new", path))
	}
	find := func() int {
		if len(args) < 3 {
			fmt.Println("chybí jméno klíče")
			os.Exit(2)
		}
		i := slices.IndexFunc(l, func(k *apiKey) bool { return k.Name == args[2] })
		if i < 0 {
			fmt.Println("klíč", args[2], "neexistuje")
			os.Exit(1)
		}
		return i
	}
	switch cmd {
	case "add":
		if len(args) < 3 {
			fmt.Println("chybí jméno klíče")
			os.Exit(2)
		}
		if slices.ContainsFunc(l, func(k *apiKey) bool { return k.Name == args[2] }) {
			fmt.Println("klíč s tímto jménem už existuje")
			os.Exit(1)
		}
		per := 3000.0
		if len(args) > 3 {
			v, err := strconv.ParseFloat(args[3], 64)
			if err != nil || v <= 0 {
				fmt.Println("limit je kladné číslo dotazů za minutu")
				os.Exit(2)
			}
			per = v
		}
		b := make([]byte, 24)
		rand.Read(b)
		key := "g_" + hex.EncodeToString(b)
		l = append(l, &apiKey{Hash: hashKey(key), Name: args[2], PerMin: per, Created: time.Now().UTC().Format(time.RFC3339)})
		write()
		fmt.Printf("klíč %s (%g dotazů za minutu):\n%s\nUlož si ho, znovu se ukázat nedá. Server ho začne přijímat do 15 s.\n", args[2], per, key)
	case "list":
		var use map[string]map[string]*keyUse
		if b, err := os.ReadFile(dir + "/usage.json"); err == nil {
			json.Unmarshal(b, &use)
		}
		sort.Slice(l, func(i, j int) bool { return l[i].Name < l[j].Name })
		for _, k := range l {
			var n int64
			for _, u := range use[k.Name] {
				n += u.Requests
			}
			st := ""
			if k.Disabled {
				st = " (vypnutý)"
			}
			fmt.Printf("%-24s %8g/min  %10d dotazů za 90 dní%s\n", k.Name, k.PerMin, n, st)
		}
	case "disable", "enable":
		l[find()].Disabled = cmd == "disable"
		write()
	case "remove":
		i := find()
		l = slices.Delete(l, i, i+1)
		write()
	default:
		fmt.Println("neznámý příkaz", cmd)
		os.Exit(2)
	}
}

// ---- Limit dotazů: vrací zbývající kredit a za kolik sekund bude dost na tento dotaz.
func (sv *Server) take(id string, perMin, cost float64) (ok bool, left float64, wait int) {
	if perMin <= 0 {
		return true, math.Inf(1), 0
	}
	v, _ := sv.limits.LoadOrStore(id, &bucket{n: perMin, t: time.Now()})
	b := v.(*bucket)
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.n, b.t = min(perMin, b.n+now.Sub(b.t).Minutes()*perMin), now
	if b.n < cost {
		return false, b.n, max(1, int(math.Ceil((cost-b.n)/perMin*60)))
	}
	b.n -= cost
	return true, b.n, 0
}

// ---- Stav pro kontrolu dostupnosti (Docker healthcheck, hlídání).
func (sv *Server) health(w http.ResponseWriter, r *http.Request) {
	s := sv.s
	maxLag, _ := strconv.ParseInt(env("HEALTH_MAX_LAG", "3600"), 10, 64)
	lag := time.Now().Unix() - atomic.LoadInt64(&s.time)
	var problems []string
	if s.graph == nil {
		problems = append(problems, "silniční síť se ještě načítá")
	}
	if lag > maxLag {
		problems = append(problems, fmt.Sprintf("data jsou %d s stará", lag))
	}
	if u := s.upd.Load(); u != nil && u.Err != "" && time.Since(time.Unix(u.At, 0)) < 10*time.Minute && lag > maxLag {
		problems = append(problems, "aktualizace: "+u.Err)
	}
	code := 200
	if len(problems) > 0 {
		code = 503
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"ok": code == 200, "lag_s": lag, "problems": problems, "uptime_s": int(time.Since(sv.started).Seconds())})
}

// ---- Krátká paměť odpovědí na otázky. Hlavní mezipaměť se maže s každou minutovou dávkou,
// výsledky otázek se ale tak rychle nemění. Otázka na „otevřeno teď“ platí jen do konce minuty.
type askCache struct {
	mu sync.Mutex
	m  map[string]askCached
}
type askCached struct {
	c   cached
	exp time.Time
}

func (a *askCache) get(k string) (cached, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	x, ok := a.m[k]
	if !ok || time.Now().After(x.exp) {
		return cached{}, false
	}
	return x.c, true
}
func (a *askCache) put(k string, c cached, ttl time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.m == nil || len(a.m) > 3000 {
		a.m = map[string]askCached{}
	}
	a.m[k] = askCached{c, time.Now().Add(ttl)}
}
func askKey(p Params) (string, time.Duration) {
	q := strings.Join(strings.Fields(asciiLow(p.Get("q"))), " ")
	k := q + "|" + p.Get("lat") + "|" + p.Get("lon") + "|" + p.Get("limit")
	if strings.Contains(q, "otevr") {
		return k + "|" + time.Now().Format("15:04"), time.Minute
	}
	return k, 10 * time.Minute
}

var errUnauthorized = errors.New("neznámý nebo vypnutý API klíč")

// usage: kolik klíč spotřeboval. Bez klíče vrátí jen limit pro adresu IP.
func (sv *Server) usage(p Params, r *http.Request) (any, error) {
	name, _ := r.Context().Value(keyCtx{}).(string)
	if name == "" {
		return map[string]any{"key": nil, "per_min": sv.perMin, "note": "bez klíče platí limit na adresu IP; klíč pošli v hlavičce X-API-Key"}, nil
	}
	days, err := p.num("days", 30, 1, 90)
	if err != nil {
		return nil, err
	}
	var per float64
	sv.keys.mu.RLock()
	for _, k := range sv.keys.byHash {
		if k.Name == name {
			per = k.PerMin
		}
	}
	sv.keys.mu.RUnlock()
	return map[string]any{"key": name, "per_min": per, "days": sv.keys.report(name, int(days))}, nil
}
