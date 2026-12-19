package main

import (
	"encoding/json"
	"net/http"
	"strings"
)

// Jediný popis API je ve web/api.json. Kreslí se z něj dokumentace i strojový popis OpenAPI.
type apiDoc struct {
	Group   string      `json:"group"`
	Path    string      `json:"path"`
	Title   string      `json:"title"`
	Desc    string      `json:"desc"`
	Cost    float64     `json:"cost"`
	Params  [][5]string `json:"params"` // název, typ, výchozí hodnota („!“ = povinný), popis, příklad
	Example string      `json:"example"`
	Type    string      `json:"type"`
}

func apiDocs() (d []apiDoc) {
	b, _ := web.ReadFile("web/api.json")
	must(json.Unmarshal(b, &d))
	return
}
func openAPI(p Params, r *http.Request) (any, error) {
	paths := map[string]any{}
	for _, d := range apiDocs() {
		ps := []any{}
		for _, x := range d.Params {
			typ, in := map[string]string{"číslo": "number", "celé číslo": "integer", "ano/ne": "boolean"}[x[1]], "query"
			if typ == "" {
				typ = "string"
			}
			if strings.Contains(d.Path, "{"+x[0]+"}") {
				in = "path"
			}
			q := map[string]any{"name": x[0], "in": in, "required": x[2] == "!" || in == "path", "description": x[3], "schema": map[string]any{"type": typ}}
			if x[4] != "" {
				q["example"] = x[4]
			}
			ps = append(ps, q)
		}
		typ := d.Type
		if typ == "" {
			typ = "application/json"
		}
		ref := map[string]any{"description": "Chyba", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "object", "properties": map[string]any{"error": map[string]any{"type": "string"}}}}}}
		paths[d.Path] = map[string]any{"get": map[string]any{"tags": []string{d.Group}, "summary": d.Title, "description": d.Desc, "parameters": ps, "responses": map[string]any{"200": map[string]any{"description": "V pořádku", "content": map[string]any{typ: map[string]any{}}}, "400": ref, "404": ref, "413": ref, "429": ref, "503": ref, "504": ref}}}
	}
	return map[string]any{"openapi": "3.1.0", "info": map[string]any{"title": "GreenAPI", "version": "1", "description": "Dotazy, adresy, trasy, statistiky a historie nad daty OpenStreetMap pro Česko. Data © přispěvatelé OpenStreetMap, ODbL 1.0.", "license": map[string]any{"name": "MIT", "identifier": "MIT"}}, "servers": []any{map[string]any{"url": publicURL}}, "paths": paths}, nil
}
