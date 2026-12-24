package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func mcpPost(t *testing.T, sv *Server, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	sv.mcp(rec, httptest.NewRequest("POST", "/mcp", strings.NewReader(body)))
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("odpověď není JSON: %s", rec.Body.String())
		}
	}
	return rec.Code, out
}

func TestMCP(t *testing.T) {
	var got string
	sv := &Server{root: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + "?" + r.URL.RawQuery
		if r.URL.Path == "/v1/near" {
			w.WriteHeader(400)
			w.Write([]byte(`{"error":"chybí tags","hint":"neznámý parametr tag"}`))
			return
		}
		w.Write([]byte(`{"ok":true}`))
	})}
	code, r := mcpPost(t, sv, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	res, _ := r["result"].(map[string]any)
	if code != 200 || res["protocolVersion"] != "2025-06-18" || res["instructions"] == "" {
		t.Fatalf("initialize: %d %v", code, r)
	}
	if code, _ := mcpPost(t, sv, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != 202 {
		t.Errorf("oznámení má vrátit 202, ne %d", code)
	}
	_, r = mcpPost(t, sv, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := r["result"].(map[string]any)["tools"].([]any)
	names := map[string]bool{}
	for _, x := range tools {
		tl := x.(map[string]any)
		n := tl["name"].(string)
		if names[n] || n == "" || strings.ContainsAny(n, "/{}") {
			t.Errorf("špatné nebo opakované jméno nástroje %q", n)
		}
		names[n] = true
	}
	for _, n := range []string{"ask", "search", "route", "query", "object", "transit", "near"} {
		if !names[n] {
			t.Errorf("chybí nástroj %s", n)
		}
	}
	if names["search_v1"] || names["interpreter"] {
		t.Error("kopie pro kompatibilitu nemají být nástroji")
	}
	_, r = mcpPost(t, sv, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"object","arguments":{"type":"way","id":123,"at":"24h"}}}`)
	if got != "/v1/object/way/123?at=24h" || r["result"].(map[string]any)["isError"] != false {
		t.Errorf("object: %s %v", got, r)
	}
	mcpPost(t, sv, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"route","arguments":{"points":"49.7475,13.3776;49.4405,12.9305","elevation":true}}}`)
	if !strings.Contains(got, "geometry=none") || !strings.Contains(got, "elevation=true") || !strings.Contains(got, "points=49.7475%2C13.3776%3B49.4405%2C12.9305") {
		t.Errorf("route: %s", got)
	}
	_, r = mcpPost(t, sv, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"near","arguments":{"lat":49.7,"lon":13.3,"tags":""}}}`)
	res = r["result"].(map[string]any)
	if res["isError"] != true || !strings.Contains(res["content"].([]any)[0].(map[string]any)["text"].(string), "neznámý parametr") {
		t.Errorf("chyba nástroje: %v", r)
	}
	_, r = mcpPost(t, sv, `{"jsonrpc":"2.0","id":6,"method":"nic"}`)
	if r["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Errorf("neznámá metoda: %v", r)
	}
}

// Parametr key je v taginfo a /v1/tags/info klíč OSM, ne API klíč
func TestKeyParamIsOSMKey(t *testing.T) {
	r := httptest.NewRequest("GET", "/v1/tags/info?key=surface", nil)
	if k := requestKey(r, Params{query("key=surface")}); k != "" {
		t.Errorf("key=surface se nemá brát jako API klíč, vyšlo %q", k)
	}
	if k := requestKey(r, Params{query("api_key=g_x")}); k != "g_x" {
		t.Errorf("api_key se má brát jako API klíč, vyšlo %q", k)
	}
}
