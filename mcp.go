package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// ---- MCP (Model Context Protocol) pro AI agenty: POST /mcp, JSON-RPC 2.0, transport Streamable HTTP.
// Nástroje vznikají z web/api.json, takže odpovídají dokumentaci. Každé volání projde běžným API
// včetně limitu, mezipaměti a API klíče, server tedy nic nepočítá dvakrát jinak.

const mcpVersion = "2025-11-25"

var mcpVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// Adresy, které agent nepotřebuje: kopie pro kompatibilitu s jinými API, RSS a velké geometrie.
var mcpSkip = map[string]bool{"/api/interpreter": true, "/search": true, "/reverse": true, "/route/v1/{profile}/{coordinates}": true,
	"/api/4/keys/all": true, "/api/4/key/values": true, "/api/4/key/stats": true, "/api/4/tag/stats": true, "/api/status": true,
	"/openapi.json": true, "/v1/feed": true, "/v1/weekly/feed": true, "/v1/health": true, "/v1/stats/shapes": true, "/v1/changes/points": true}

// Krátký anglický úvod k nástrojům, které agenti používají nejčastěji. Zbytek popisu je česky z dokumentace.
var mcpEN = map[string]string{
	"ask":         "Answer a plain-language question about places in Czechia (e.g. 'pharmacies in Brno open at 20:00').",
	"search":      "Geocode: find addresses and places in Czechia by text.",
	"suggest":     "Autocomplete place names and addresses.",
	"reverse":     "Reverse geocode: address and nearest road/place for a coordinate.",
	"near":        "Nearest OSM objects with given tags (e.g. amenity=cafe) around a point.",
	"route":       "Route by car, bike or foot between 2–25 points, with options (avoid, prefer, elevation…).",
	"elevation":   "Terrain elevation for points or a line profile.",
	"matrix":      "Travel-time matrix between many points.",
	"reach":       "Isochrones: area reachable within N minutes (GeoJSON).",
	"along":       "Places with given tags along a route, with detour time.",
	"transit":     "Public transport journey planner (trains, buses, trams) using timetables.",
	"departures":  "Upcoming departures from a public transport stop.",
	"stops":       "Find public transport stops.",
	"query":       "Run an Overpass QL query on live OpenStreetMap data of Czechia.",
	"object":      "One OSM object (node/way/relation) with tags and geometry, optionally at a past time.",
	"history":     "Change history of one OSM object.",
	"changes":     "Recent OSM edits in an area or by tags/user.",
	"stats":       "Mapping statistics of a municipality/district/region.",
	"stats_areas": "Find administrative areas by name for the stats tools.",
	"stats_rank":  "Rank areas by a statistic.",
	"quality":     "Mapping quality score of an area.",
	"tags":        "OSM tag keys used in Czechia.",
	"tags_info":   "Usage details of an OSM key or tag in Czechia.",
	"status":      "Server and data freshness status.",
	"usage":       "API key usage.",
}

type mcpTool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`
	path        string
}

func mcpName(path string) string {
	p := strings.TrimPrefix(path, "/v1/")
	if i := strings.Index(p, "/{"); i >= 0 {
		p = p[:i]
	}
	return strings.ReplaceAll(p, "/", "_")
}

var mcpTools = sync.OnceValue(func() []mcpTool {
	var out []mcpTool
	for _, d := range apiDocs() {
		if mcpSkip[d.Path] {
			continue
		}
		props, req := map[string]any{}, []string{}
		for _, x := range d.Params {
			typ := map[string]string{"číslo": "number", "celé číslo": "integer", "ano/ne": "boolean"}[x[1]]
			if typ == "" {
				typ = "string"
			}
			p := map[string]any{"type": typ, "description": x[3]}
			if x[2] != "" && x[2] != "!" {
				p["description"] = fmt.Sprintf("%s (výchozí %s)", x[3], x[2])
			}
			if x[4] != "" {
				p["examples"] = []string{x[4]}
			}
			props[x[0]] = p
			if x[2] == "!" || strings.Contains(d.Path, "{"+x[0]+"}") {
				req = append(req, x[0])
			}
		}
		name := mcpName(d.Path)
		desc := d.Desc
		if en := mcpEN[name]; en != "" {
			desc = en + "\n\n" + desc
		}
		if name == "route" {
			desc += "\n\nGeometrie se bez parametru geometry nevrací (agent ji obvykle nepotřebuje), pro čáru pošli geometry=polyline nebo geojson."
		}
		schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(req) > 0 {
			schema["required"] = req
		}
		out = append(out, mcpTool{Name: name, Title: d.Title, Description: desc, InputSchema: schema, path: d.Path,
			Annotations: map[string]any{"readOnlyHint": true, "idempotentHint": true, "destructiveHint": false, "openWorldHint": false}})
	}
	return out
})

const mcpInstructions = `GreenAPI: živá data OpenStreetMap pro Česko (aktualizace každou minutu), hledání adres, trasy, MHD, výšky, statistiky a historie změn.
Souřadnice jsou WGS84 v pořadí šířka,délka (lat,lon). Více bodů se odděluje středníkem: "49.7475,13.3776;49.4405,12.9305".
Tagy OSM se zadávají jako klíč=hodnota, alternativy svislítkem: amenity=cafe|restaurant.
Pro otázky typu „kde je nejbližší…“ nebo „co je otevřeno“ zkus nejdřív nástroj ask, pro přesnou práci near, search a query (Overpass QL).
Data © přispěvatelé OpenStreetMap (ODbL), výsledky uváděj s tímto zdrojem.
GreenAPI: live OpenStreetMap data for Czechia. Coordinates are lat,lon. Answers are JSON; Czech field descriptions.`

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func rpcResult(id json.RawMessage, v any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "result": v}
}
func rpcError(id json.RawMessage, code int, msg string) map[string]any {
	if id == nil {
		id = json.RawMessage("null")
	}
	return map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}}
}

func (sv *Server) mcp(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Headers", "Content-Type, Accept, Authorization, X-API-Key, Mcp-Session-Id, Mcp-Protocol-Version, Last-Event-ID")
	h.Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
	h.Set("Access-Control-Expose-Headers", "Mcp-Session-Id")
	switch r.Method {
	case "OPTIONS":
		w.WriteHeader(204)
		return
	case "GET": // server neposílá zprávy sám od sebe, proud SSE nenabízí
		h.Set("Allow", "POST")
		http.Error(w, "GreenAPI MCP: posílej JSON-RPC metodou POST", 405)
		return
	case "POST":
	default:
		h.Set("Allow", "POST")
		w.WriteHeader(405)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeJSON(w, 413, rpcError(nil, -32600, "zpráva je větší než 1 MB"))
		return
	}
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '[' { // dávka (starší verze protokolu)
		var list []rpcReq
		if json.Unmarshal(b, &list) != nil {
			writeJSON(w, 400, rpcError(nil, -32700, "neplatný JSON"))
			return
		}
		var out []any
		for _, q := range list {
			if res := sv.mcpHandle(r, q); res != nil {
				out = append(out, res)
			}
		}
		if len(out) == 0 {
			w.WriteHeader(202)
			return
		}
		writeJSON(w, 200, out)
		return
	}
	var q rpcReq
	if err := json.Unmarshal(b, &q); err != nil || q.Method == "" && q.ID == nil {
		writeJSON(w, 400, rpcError(nil, -32700, "neplatný JSON-RPC"))
		return
	}
	res := sv.mcpHandle(r, q)
	if res == nil { // oznámení nebo odpověď klienta
		w.WriteHeader(202)
		return
	}
	writeJSON(w, 200, res)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.Encode(v)
}

// mcpHandle vrátí odpověď, nebo nil u oznámení.
func (sv *Server) mcpHandle(r *http.Request, q rpcReq) map[string]any {
	if q.ID == nil { // notifications/initialized, notifications/cancelled…
		return nil
	}
	switch q.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(q.Params, &p)
		v := mcpVersion
		if slices.Contains(mcpVersions, p.ProtocolVersion) {
			v = p.ProtocolVersion
		}
		return rpcResult(q.ID, map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "greenapi", "title": "GreenAPI – OpenStreetMap pro Česko", "version": "1", "websiteUrl": publicURL + "/docs#mcp"},
			"instructions":    mcpInstructions,
		})
	case "ping":
		return rpcResult(q.ID, map[string]any{})
	case "tools/list":
		return rpcResult(q.ID, map[string]any{"tools": mcpTools()})
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if json.Unmarshal(q.Params, &p) != nil {
			return rpcError(q.ID, -32602, "neplatné parametry")
		}
		i := slices.IndexFunc(mcpTools(), func(t mcpTool) bool { return t.Name == p.Name })
		if i < 0 {
			return rpcError(q.ID, -32602, "neznámý nástroj "+p.Name)
		}
		return rpcResult(q.ID, sv.mcpCall(r, mcpTools()[i], p.Arguments))
	case "resources/list":
		return rpcResult(q.ID, map[string]any{"resources": []any{}})
	case "prompts/list":
		return rpcResult(q.ID, map[string]any{"prompts": []any{}})
	}
	return rpcError(q.ID, -32601, "metodu "+q.Method+" server nezná")
}

const mcpMaxText = 120 << 10

// mcpCall zavolá odpovídající adresu API uvnitř serveru a vrátí výsledek jako text pro model.
func (sv *Server) mcpCall(r *http.Request, t mcpTool, args map[string]any) map[string]any {
	path, v := t.path, url.Values{}
	for k, a := range args {
		s := ""
		switch x := a.(type) {
		case string:
			s = x
		case bool:
			s = fmt.Sprint(x)
		case float64:
			s = strconv.FormatFloat(x, 'f', -1, 64)
		case []any:
			var l []string
			for _, y := range x {
				l = append(l, fmt.Sprint(y))
			}
			s = strings.Join(l, ",")
		case nil:
			continue
		default:
			s = fmt.Sprint(x)
		}
		if strings.Contains(path, "{"+k+"}") {
			path = strings.ReplaceAll(path, "{"+k+"}", url.PathEscape(s))
			continue
		}
		v.Set(k, s)
	}
	if strings.Contains(path, "{") {
		return mcpErr("chybí parametr v adrese " + path)
	}
	if t.Name == "route" && v.Get("geometry") == "" && v.Get("format") == "" {
		v.Set("geometry", "none")
	}
	in := httptest.NewRequestWithContext(r.Context(), "GET", path+"?"+v.Encode(), nil)
	in.RemoteAddr = r.RemoteAddr
	for _, k := range []string{"X-Forwarded-For", "X-API-Key", "Authorization"} {
		if x := r.Header.Get(k); x != "" {
			in.Header.Set(k, x)
		}
	}
	rec := httptest.NewRecorder()
	sv.root.ServeHTTP(rec, in)
	body := rec.Body.String()
	if rec.Code >= 400 {
		var e struct {
			Error string `json:"error"`
			Hint  string `json:"hint"`
		}
		if json.Unmarshal(rec.Body.Bytes(), &e) == nil && e.Error != "" {
			msg := fmt.Sprintf("Chyba %d: %s", rec.Code, e.Error)
			if e.Hint != "" {
				msg += " (" + e.Hint + ")"
			}
			if ra := rec.Header().Get("Retry-After"); ra != "" {
				msg += ", zkus to znovu za " + ra + " s"
			}
			return mcpErr(msg)
		}
		return mcpErr(fmt.Sprintf("Chyba %d", rec.Code))
	}
	if len(body) > mcpMaxText {
		cut := strings.LastIndexByte(body[:mcpMaxText], '\n')
		if cut < mcpMaxText/2 {
			cut = mcpMaxText
		}
		body = body[:cut] + fmt.Sprintf("\n… výsledek zkrácen z %d kB, zmenši oblast, přidej filtr nebo limit", len(rec.Body.String())>>10)
	}
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": body}}, "isError": false}
}
func mcpErr(msg string) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": msg}}, "isError": true}
}
