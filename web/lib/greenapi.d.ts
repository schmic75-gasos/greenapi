export type LatLon = [number, number] | { lat: number; lon: number } | { lat: number; lng: number };
export type BBox = [number, number, number, number] | string | { getSouth(): number; getWest(): number; getNorth(): number; getEast(): number };
export interface CallOptions { signal?: AbortSignal; text?: boolean }
export type Params = Record<string, string | number | boolean | string[] | null | undefined>;
export interface Place { type: 'node' | 'way' | 'relation'; id: number; kind: string; name?: string; label: string; lat: number; lon: number; distance_m?: number; address?: Record<string, string>; tags?: Record<string, string> }
export interface RouteOptions {
  profile?: 'car' | 'motorcycle' | 'van' | 'camper' | 'bus' | 'truck_light' | 'truck' | 'bike' | 'road_bike' | 'gravel' | 'mtb' | 'ebike' | 'cargo_bike' | 'kids_bike' | 'escooter'
    | 'foot' | 'walk' | 'stroller' | 'wheelchair' | 'running' | 'mountain_hiking' | 'via_ferrata' | 'snowshoe' | 'canoe' | 'motorboat' | 'nordic_ski';
  sac_max?: number; mtb_max?: number; marked?: boolean; conditional?: boolean; depart?: string; type?: 'fastest' | 'shortest' | 'balanced'; avoid?: string | string[]; exclude?: string | string[]; prefer?: string | string[];
  hills?: number; speed?: number; max_speed?: number; bike?: 'city' | 'road' | 'gravel' | 'mtb' | 'ebike'; wheelchair?: boolean; hgv?: boolean; height?: number; width?: number; length?: number; weight?: number; axle_load?: number;
  avoid_areas?: string; avoid_ways?: string | number[]; alternatives?: number; optimize?: boolean; roundtrip?: boolean; depart?: string; elevation?: boolean; details?: boolean; steps?: boolean | 'false'; geometry?: 'geojson' | 'polyline' | 'polyline6' | 'none';
}
export interface Step { turn: string; name: string; distance_m: number; duration_s: number; lat: number; lon: number }
export interface Route { profile: string; distance_m: number; duration_s: number; arrive: string; legs: { distance_m: number; duration_s: number; steps?: Step[] }[]; geometry?: any; climb_m?: number; descent_m?: number; elevation?: [number, number][]; composition_m?: Record<string, Record<string, number>>; alternatives?: Route[]; order?: number[] }
export interface Change { time: string; action: 'create' | 'modify' | 'delete' | 'geometry'; type: string; id: number; lat: number; lon: number; name?: string; kind?: string; user?: string; changeset?: number; tags_changed?: Record<string, [string | null, string | null]> }
export class GreenError extends Error { status: number; retryAfter?: number; code?: string; param?: string; hint?: string }
export class GreenAPI {
  constructor(options?: { base?: string; retries?: number; timeout?: number; fetch?: typeof fetch; key?: string });
  base: string;
  call<T = any>(path: string, params?: Params, options?: CallOptions): Promise<T>;
  ask(q: string, o?: Params, x?: CallOptions): Promise<{ understood: string; used: any; results: Place[] }>;
  search(q: string, o?: Record<string, any>, x?: CallOptions): Promise<Place[]>; suggest(q: string, o?: Params, x?: CallOptions): Promise<Place[]>;
  reverse(lat: number, lon: number, x?: CallOptions): Promise<any>; near(lat: number, lon: number, tags: string, o?: Params, x?: CallOptions): Promise<Place[]>;
  route(points: LatLon[] | string, o?: RouteOptions, x?: CallOptions): Promise<Route>; matrix(from: LatLon[] | string, to?: LatLon[] | string | null, o?: Params, x?: CallOptions): Promise<(number | null)[][]>;
  reach(lat: number, lon: number, minutes: number | number[], o?: Params, x?: CallOptions): Promise<any>; along(from: LatLon, to: LatLon, tags: string, o?: Params, x?: CallOptions): Promise<any>;
  elevation(points: LatLon[] | string, o?: Params, x?: CallOptions): Promise<any>; transit(from: LatLon, to: LatLon, o?: Params, x?: CallOptions): Promise<any>; departures(o?: Params, x?: CallOptions): Promise<any>;
  query<T = any>(data: string, x?: CallOptions): Promise<T>; object(type: string, id: number, o?: Params, x?: CallOptions): Promise<any>; history(type: string, id: number, o?: Params, x?: CallOptions): Promise<any>;
  changes(o?: Record<string, any>, x?: CallOptions): Promise<{ changes: Change[]; more: boolean; data_time: string; available_from: string }>; qa(o?: Record<string, any>, x?: CallOptions): Promise<any>;
  watch(o: Record<string, any>, onChange: (c: Change) => void, options?: { interval?: number; onError?(e: unknown): void }): () => void;
  stats(area?: string | number, x?: CallOptions): Promise<any>; rank(metric: string, o?: Params, x?: CallOptions): Promise<any[]>; quality(area?: string | number, x?: CallOptions): Promise<any>; weekly(o?: Params, x?: CallOptions): Promise<any>;
  tag(key: string, value?: string, o?: Params, x?: CallOptions): Promise<any>; status(x?: CallOptions): Promise<any>;
  usage(o?: { days?: number }, x?: CallOptions): Promise<{ key: string | null; per_min: number; days?: Record<string, { requests: number; cost: number; limited: number }> }>;
  gpx(points: LatLon[] | string, o?: RouteOptions, x?: CallOptions): Promise<string>;
  embed(target: string | Element, what?: Record<string, any> & { view?: [number, number, number] }, options?: { height?: number | string }): HTMLIFrameElement;
}
export default GreenAPI;
