package main

import (
	"net/http"
	"slices"
	"strings"
)

// ---- Profily tras: každý stojí na jednom ze tří základních (auto, kolo, pěšky) a mění, jak se počítá cena
// úseků. Lodě a běžky mají vlastní malou síť (altnet.go).
type Preset struct {
	Name, Label, Group string
	Base               int
	Special            string // boat, motorboat, ski: vlastní síť
	apply              func(o *RouteOpt)
}

var presets = []Preset{
	{"foot", "Turistika", "Pěšky", FOOT, "", nil},
	{"hiking", "Turistika", "Pěšky", FOOT, "", nil},
	{"walk", "Procházka (bez náročných stezek)", "Pěšky", FOOT, "", func(o *RouteOpt) { o.sacMax, o.mode = 1, "walk"; o.prefer |= fPaved | fSidewalk }},
	{"stroller", "S kočárkem", "Pěšky", FOOT, "", func(o *RouteOpt) { o.sacMax, o.mode, o.speedK = 1, "stroller", .85 }},
	{"wheelchair", "Na vozíku", "Pěšky", FOOT, "", func(o *RouteOpt) { o.wheel, o.speedK, o.sacMax = true, .8, 1 }},
	{"running", "Běh", "Pěšky", FOOT, "", func(o *RouteOpt) { o.sacMax, o.mode, o.speedK = 3, "running", 2 }},
	{"mountain_hiking", "Vysokohorská turistika", "Pěšky", FOOT, "", func(o *RouteOpt) { o.mode, o.sacMax = "mountain", 6 }},
	{"via_ferrata", "Ferraty (s vybavením)", "Pěšky", FOOT, "", func(o *RouteOpt) { o.mode, o.sacMax = "ferrata", 6 }},
	{"snowshoe", "Na sněžnicích", "Pěšky", FOOT, "", func(o *RouteOpt) { o.mode, o.speedK = "snowshoe", .6; o.avoid |= fMain | fTrunk }},
	{"bike", "Městské kolo", "Kolo", BIKE, "", nil},
	{"city_bike", "Městské kolo", "Kolo", BIKE, "", nil},
	{"road_bike", "Silniční kolo", "Kolo", BIKE, "", func(o *RouteOpt) { o.bike = "road" }},
	{"gravel", "Gravel", "Kolo", BIKE, "", func(o *RouteOpt) { o.bike = "gravel" }},
	{"mtb", "Horské kolo", "Kolo", BIKE, "", func(o *RouteOpt) { o.bike = "mtb" }},
	{"ebike", "Elektrokolo", "Kolo", BIKE, "", func(o *RouteOpt) { o.bike, o.speedK = "ebike", 1.25 }},
	{"cargo_bike", "Nákladní kolo", "Kolo", BIKE, "", func(o *RouteOpt) { o.mode, o.speedK = "cargo", .85; o.exclude |= fSteps }},
	{"kids_bike", "S dětmi na kole", "Kolo", BIKE, "", func(o *RouteOpt) { o.mode, o.speedK = "kids", .6; o.prefer |= fCycle | fQuiet }},
	{"escooter", "Elektrokoloběžka", "Kolo", BIKE, "", func(o *RouteOpt) { o.mode, o.maxSpeed = "escooter", 20; o.exclude |= fSteps }},
	{"car", "Osobní auto", "Auto", CAR, "", nil},
	{"motorcycle", "Motocykl", "Auto", CAR, "", func(o *RouteOpt) { o.mode = "motorcycle"; o.avoid |= fUnpaved }},
	{"van", "Dodávka do 3,5 t", "Auto", CAR, "", func(o *RouteOpt) { o.height, o.width, o.length, o.weight, o.maxSpeed = 28, 22, 13, 7, 120 }},
	{"camper", "Obytné auto", "Auto", CAR, "", func(o *RouteOpt) { o.height, o.width, o.length, o.weight, o.maxSpeed = 32, 24, 15, 7, 100 }},
	{"bus", "Autobus", "Auto", CAR, "", func(o *RouteOpt) {
		o.hgv, o.height, o.width, o.length, o.weight, o.maxSpeed = true, 36, 26, 25, 37, 90
	}},
	{"truck_light", "Nákladní auto do 7,5 t", "Auto", CAR, "", func(o *RouteOpt) {
		o.hgv, o.height, o.width, o.length, o.weight, o.maxSpeed = true, 34, 25, 18, 15, 80
	}},
	{"truck", "Kamion", "Auto", CAR, "", func(o *RouteOpt) {
		o.hgv, o.height, o.width, o.length, o.weight, o.axle, o.maxSpeed = true, 40, 26, 33, 80, 23, 80
	}},
	{"canoe", "Kanoe a raft", "Na vodě", FOOT, "boat", nil},
	{"boat", "Kanoe a raft", "Na vodě", FOOT, "boat", nil},
	{"motorboat", "Motorový člun", "Na vodě", FOOT, "motorboat", nil},
	{"nordic_ski", "Běžky", "Na sněhu", FOOT, "ski", nil},
	{"ski", "Běžky", "Na sněhu", FOOT, "ski", nil},
}

func presetOf(name string) *Preset {
	for i := range presets {
		if presets[i].Name == name {
			return &presets[i]
		}
	}
	return nil
}

// profileNames: seznam pro dokumentaci a chybové hlášky (bez dvojic se stejným významem)
func profileNames() string {
	var l []string
	for _, p := range presets {
		if !slices.Contains([]string{"hiking", "city_bike", "boat", "ski"}, p.Name) {
			l = append(l, p.Name)
		}
	}
	return strings.Join(l, ", ")
}

// modePrice: úprava rychlosti a ceny úseku podle profilu. v je rychlost ze základní sítě v km/h.
// Vrací novou rychlost, násobek ceny a zda je úsek pro profil neprůjezdný.
func (o *RouteOpt) modePrice(v float64, a *WayAttr) (float64, float64, bool) {
	k := 1.0
	if o.sacMax > 0 && a.SAC > o.sacMax {
		return 0, 0, true
	}
	if o.mtbMax > 0 && a.MTB > o.mtbMax {
		return 0, 0, true
	}
	switch o.mode {
	case "walk":
		if a.Vis >= 4 {
			k *= 3
		}
	case "stroller":
		if a.Flags&fSteps != 0 || a.Smooth >= 6 || a.Vis >= 4 {
			return 0, 0, true
		}
		if a.Flags&fUnpaved != 0 {
			k *= 2.5
		}
		if a.Flags&fCobble != 0 || a.Smooth >= 4 {
			k *= 2
		}
		if a.Inc >= 10 {
			k *= 2
		}
	case "running":
		if a.Flags&fSteps != 0 {
			k *= 2
		}
	case "mountain": // základní síť náročné stezky zpomaluje, tady jen mírněji
		v = max(v, map[uint8]float64{3: 3.5, 4: 2.5, 5: 2, 6: 1.5}[a.SAC])
	case "ferrata":
		v = max(v, map[uint8]float64{3: 3.5, 4: 2.5, 5: 2, 6: 1.5}[a.SAC])
		if a.Flags&fFerrata != 0 {
			v = 1.5
		}
	case "snowshoe": // ve sněhu na povrchu nezáleží, náročnost ano (rychlost už obsahuje zpomalení profilu)
		v = 5 * o.speedK * max(.4, 1-.15*float64(max(a.SAC, 1)-1))
	case "cargo":
		if a.Flags&fUnpaved != 0 || a.Smooth >= 4 {
			k *= 3
		}
		if a.MTB >= 2 {
			return 0, 0, true
		}
	case "kids":
		if a.Flags&(fMain|fTrunk) != 0 {
			k *= 15
		}
		if a.MTB >= 3 {
			return 0, 0, true
		}
	case "escooter": // kostky a nezpevněné cesty silně znevýhodnit, ale nezakázat: start bývá na náměstí
		if a.Smooth >= 6 || a.MTB >= 2 {
			return 0, 0, true
		}
		if a.Flags&fCobble != 0 || a.Smooth >= 4 {
			k *= 4
		}
		if a.Flags&fUnpaved != 0 {
			k *= 6
		}
		if a.Flags&(fMain|fTrunk) != 0 {
			k *= 3
		}
	case "motorcycle":
		v = min(v*1.05, 130)
	}
	if o.bike == "mtb" && a.MTB >= 3 { // základní kolo technické úseky skoro nevyjede, horské ano
		v = max(v, float64(10-a.MTB))
	}
	return v, k, false
}

// profilesAPI: seznam profilů pro výběr v aplikacích (/v1/profiles)
func (sv *Server) profilesAPI(p Params, r *http.Request) (any, error) {
	out := []map[string]any{}
	for _, pr := range presets {
		if slices.Contains([]string{"hiking", "city_bike", "boat", "ski"}, pr.Name) {
			continue
		}
		base := profName[pr.Base]
		if pr.Special != "" {
			base = pr.Special
		}
		out = append(out, map[string]any{"name": pr.Name, "label": pr.Label, "group": pr.Group, "base": base})
	}
	return map[string]any{"profiles": out}, nil
}
