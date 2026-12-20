"use client";

import { useMemo, useState } from "react";
import type { NetworkEdge, NetworkNode, NetworkResponse } from "@/lib/api";
import { formatMinor, formatMinorShort } from "@/lib/format";
import { Empty } from "./Card";

const MAX_CLUSTERS = 4;
const OPEN_COLOR = "#5b6a2c";
const SETTLED_COLOR = "#3a9a04";
const SHORT_COLOR = "#b4553a";

type Cluster = { ids: string[]; edges: NetworkEdge[]; total: number };
type Hover = { kind: "node"; id: string } | { kind: "edge"; key: string } | null;

const edgeKey = (e: NetworkEdge) => `${e.payer_bank_id}>${e.payee_bank_id}`;

/** Groups the payment graph into connected clusters (union-find), largest first. */
function buildClusters(edges: NetworkEdge[]): Cluster[] {
  const parent = new Map<string, string>();
  const find = (x: string): string => {
    if (!parent.has(x)) parent.set(x, x);
    let r = x;
    while (parent.get(r) !== r) r = parent.get(r)!;
    parent.set(x, r);
    return r;
  };
  for (const e of edges) parent.set(find(e.payer_bank_id), find(e.payee_bank_id));
  const groups = new Map<string, NetworkEdge[]>();
  for (const e of edges) {
    const root = find(e.payer_bank_id);
    groups.set(root, [...(groups.get(root) ?? []), e]);
  }
  return [...groups.values()]
    .map((es) => {
      // order banks by first appearance along the edges, so linked banks sit next to each other
      const ids: string[] = [];
      for (const e of es) for (const id of [e.payer_bank_id, e.payee_bank_id]) if (!ids.includes(id)) ids.push(id);
      return { ids, edges: es, total: es.reduce((s, e) => s + e.total_minor, 0) };
    })
    // richest structure first (most banks), then by value
    .sort((a, b) => b.ids.length - a.ids.length || b.total - a.total);
}

export function NetworkFlow({ net, max = MAX_CLUSTERS, wide = false }: { net: NetworkResponse; max?: number; wide?: boolean }) {
  const [hover, setHover] = useState<Hover>(null);
  const clusters = useMemo(() => buildClusters(net.edges), [net.edges]);
  const byId = useMemo(() => new Map(net.nodes.map((n) => [n.bank_id, n])), [net.nodes]);
  const shown = clusters.slice(0, max);
  if (shown.length === 0) return <Empty text="No payment flows between banks yet." />;

  const maxEdge = Math.max(...shown.flatMap((c) => c.edges.map((e) => e.total_minor)));
  const shortInShown = shown.flatMap((c) => c.ids).filter((id) => byId.get(id)?.insufficient_liquidity).length;

  return (
    <div>
      <div className={`grid grid-cols-1 gap-4 ${wide && shown.length === 1 ? "" : "sm:grid-cols-2"}`}>
        {shown.map((c, i) => (
          <ClusterView key={c.ids[0]} index={i + 1} cluster={c} byId={byId} maxEdge={maxEdge} hover={hover} setHover={setHover} wide={wide} single={shown.length === 1} />
        ))}
      </div>

      <DetailPanel hover={hover} byId={byId} edges={net.edges} />

      <div className="mt-5 flex flex-wrap items-center gap-x-6 gap-y-2.5 border-t border-ink/[0.07] pt-4 text-xs text-ink/65">
        <LegendLine color={SETTLED_COLOR} label="Settled flow" />
        <LegendLine color={OPEN_COLOR} label="Open payments" dashed />
        <LegendDot fill="#4a6fa5" label="Bank (size = money moved)" />
        <LegendDot fill={SHORT_COLOR} ring label="Short of liquidity" />
        <span className="text-ink/45 sm:ml-auto">
          {shown.length} largest of {clusters.length} clusters · {shortInShown} banks short · line width = amount · hover a bank or flow for amounts
        </span>
      </div>
      <p className="mt-2 text-[11px] leading-relaxed text-ink/40">{`Potential exposure only: a path shows where a delay could spread, not a proven dependency.`}</p>
    </div>
  );
}

// Muted, distinguishable bank colours (assigned by bank code, so a bank keeps its colour). Dark enough for white rings.
const PALETTE = ["#3f7d5a", "#c0793a", "#4a6fa5", "#9a5b9e", "#b8a02e", "#2f8f96", "#a9565f", "#6b7a3a"];

type Pt = { x: number; y: number };

/**
 * A deterministic force-directed layout (Fruchterman-Reingold): banks that exchange more money sit closer, every
 * bank pushes the others away. Same input, same picture: it starts on a circle and uses no randomness.
 * Above 120 banks it stays on the circle, because the cost grows with the square of the bank count.
 */
function layout(ids: string[], edges: NetworkEdge[], w: number, h: number, padX: number, padY: number): Map<string, Pt> {
  const n = ids.length, idx = new Map(ids.map((id, i) => [id, i]));
  const cx = w / 2, cy = h / 2;
  const pts: Pt[] = ids.map((_, i) => {
    const a = (i / n) * Math.PI * 2 - Math.PI / 2;
    return { x: cx + (w / 2 - padX) * 0.8 * Math.cos(a), y: cy + (h / 2 - padY) * 0.8 * Math.sin(a) };
  });
  if (n > 2 && n <= 120) {
    const pair = new Map<string, number>();
    const maxV = Math.max(...edges.map((e) => e.total_minor), 1);
    for (const e of edges) {
      const i = idx.get(e.payer_bank_id)!, j = idx.get(e.payee_bank_id)!;
      const k = i < j ? `${i}:${j}` : `${j}:${i}`;
      pair.set(k, (pair.get(k) ?? 0) + 0.4 + (e.total_minor / maxV) * 1.6);
    }
    const k0 = Math.sqrt((w * h) / n) * 0.75;
    const iters = 220;
    for (let it = 0; it < iters; it++) {
      const t = (1 - it / iters) * Math.min(w, h) * 0.08 + 0.2;
      const dx = new Array<number>(n).fill(0), dy = new Array<number>(n).fill(0);
      for (let i = 0; i < n; i++) for (let j = i + 1; j < n; j++) {
        let ex = pts[i].x - pts[j].x, ey = pts[i].y - pts[j].y;
        let d = Math.hypot(ex, ey);
        if (d < 0.01) { ex = 0.01 * (i - j); ey = 0.01; d = Math.hypot(ex, ey); }
        const f = (k0 * k0) / d;
        dx[i] += (ex / d) * f; dy[i] += (ey / d) * f; dx[j] -= (ex / d) * f; dy[j] -= (ey / d) * f;
      }
      for (const [key, wgt] of pair) {
        const [i, j] = key.split(":").map(Number);
        const ex = pts[i].x - pts[j].x, ey = pts[i].y - pts[j].y, d = Math.hypot(ex, ey) || 0.01;
        const f = ((d * d) / k0) * wgt * 0.5;
        dx[i] -= (ex / d) * f; dy[i] -= (ey / d) * f; dx[j] += (ex / d) * f; dy[j] += (ey / d) * f;
      }
      for (let i = 0; i < n; i++) {
        dx[i] += (cx - pts[i].x) * 0.02; dy[i] += (cy - pts[i].y) * 0.02; // gentle pull to the centre
        const d = Math.hypot(dx[i], dy[i]) || 1, m = Math.min(d, t);
        pts[i].x += (dx[i] / d) * m; pts[i].y += (dy[i] / d) * m;
      }
    }
    // Fit the picture into the box (keeping its shape), leaving room for the labels.
    const xs = pts.map((p) => p.x), ys = pts.map((p) => p.y);
    const minX = Math.min(...xs), maxX = Math.max(...xs), minY = Math.min(...ys), maxY = Math.max(...ys);
    const sx = (w - 2 * padX) / Math.max(maxX - minX, 1), sy = (h - 2 * padY) / Math.max(maxY - minY, 1);
    const sc = Math.min(sx, sy);
    const ox = cx - ((minX + maxX) / 2) * sc, oy = cy - ((minY + maxY) / 2) * sc;
    for (const p of pts) { p.x = p.x * sc + ox; p.y = p.y * sc + oy; }
  } else if (n === 2) {
    pts[0] = { x: cx - (w / 2 - padX) * 0.7, y: cy }; pts[1] = { x: cx + (w / 2 - padX) * 0.7, y: cy };
  }
  return new Map(ids.map((id, i) => [id, pts[i]]));
}

function ClusterView({ index, cluster, byId, maxEdge, hover, setHover, wide, single }: {
  index: number; cluster: Cluster; byId: Map<string, NetworkNode>; maxEdge: number; hover: Hover; setHover: (h: Hover) => void;
  wide: boolean; single: boolean;
}) {
  const n = cluster.ids.length;
  const s = wide ? (single ? 2.1 : 1.5) : 1; // drawing scale: the big page view gets bigger nodes, labels and room
  const VW = 300 * s, VH = (single ? 190 : 200) * s;
  const pos = useMemo(() => layout(cluster.ids, cluster.edges, VW, VH, 60 * s, 34 * s), [cluster, VW, VH, s]);
  const colour = useMemo(() => {
    const codes = [...cluster.ids].sort((a, b) => ((byId.get(a)?.bank_code ?? a) < (byId.get(b)?.bank_code ?? b) ? -1 : 1));
    return new Map(codes.map((id, i) => [id, PALETTE[i % PALETTE.length]]));
  }, [cluster.ids, byId]);
  const flow = new Map<string, number>();
  for (const e of cluster.edges) {
    flow.set(e.payer_bank_id, (flow.get(e.payer_bank_id) ?? 0) + e.total_minor);
    flow.set(e.payee_bank_id, (flow.get(e.payee_bank_id) ?? 0) + e.total_minor);
  }
  const maxFlow = Math.max(...flow.values());
  const radius = (id: string) => (6 + 7 * Math.sqrt((flow.get(id) ?? 0) / maxFlow)) * s * (n > 40 ? 0.6 : 1);
  const cxm = [...pos.values()].reduce((a, p) => a + p.x, 0) / n, cym = [...pos.values()].reduce((a, p) => a + p.y, 0) / n;

  const touches = (e: NetworkEdge, id: string) => e.payer_bank_id === id || e.payee_bank_id === id;
  const edgeDim = (e: NetworkEdge) =>
    hover?.kind === "node" ? !touches(e, hover.id) : hover?.kind === "edge" ? hover.key !== edgeKey(e) : false;
  const edgeOn = (e: NetworkEdge) =>
    (hover?.kind === "node" && touches(e, hover.id)) || (hover?.kind === "edge" && hover.key === edgeKey(e));
  const nodeDim = (id: string) => {
    if (hover?.kind === "node") return hover.id !== id && !cluster.edges.some((e) => touches(e, hover.id) && touches(e, id));
    if (hover?.kind === "edge") return !hover.key.split(">").includes(id);
    return false;
  };
  // Highlighted flows are drawn last, so they are on top of the faint ones.
  const edges = [...cluster.edges].sort((a, b) => Number(edgeOn(a)) - Number(edgeOn(b)));
  const showLabels = n <= 40;

  return (
    <div className="rounded-[20px] border border-ink/[0.06] bg-sage/[0.22] p-3.5 transition-colors hover:bg-sage/[0.32]">
      <div className="flex items-baseline justify-between text-[11px]">
        <span className="font-semibold uppercase tracking-wider text-ink/55">Cluster {index}</span>
        <span className="tnum text-ink/45">{n} banks · {formatMinorShort(cluster.total)}</span>
      </div>
      <svg viewBox={`0 0 ${VW} ${VH}`} className="mt-1 block w-full" role="group" aria-label={`Payment cluster ${index}`}>
        <defs>
          <marker id={`ao-${index}`} viewBox="0 0 10 10" refX="9" refY="5" markerUnits="userSpaceOnUse" markerWidth={5.5 * s} markerHeight={5.5 * s} orient="auto"><path d="M0 1L10 5L0 9z" fill={OPEN_COLOR} /></marker>
          <marker id={`as-${index}`} viewBox="0 0 10 10" refX="9" refY="5" markerUnits="userSpaceOnUse" markerWidth={5.5 * s} markerHeight={5.5 * s} orient="auto"><path d="M0 1L10 5L0 9z" fill={SETTLED_COLOR} /></marker>
        </defs>

        {edges.map((e) => {
          const a = pos.get(e.payer_bank_id)!, b = pos.get(e.payee_bank_id)!;
          const dx = b.x - a.x, dy = b.y - a.y, dist = Math.hypot(dx, dy) || 1;
          const ux = dx / dist, uy = dy / dist;
          // bend to the right of travel, so A→B and B→A separate
          const bend = Math.min(dist * 0.16, 22 * s);
          const mx = (a.x + b.x) / 2 - uy * bend, my = (a.y + b.y) / 2 + ux * bend;
          const sx = a.x + ux * (radius(e.payer_bank_id) + 2), sy = a.y + uy * (radius(e.payer_bank_id) + 2);
          const ex = b.x - ux * (radius(e.payee_bank_id) + 4 * s), ey = b.y - uy * (radius(e.payee_bank_id) + 4 * s);
          const lx = 0.25 * sx + 0.5 * mx + 0.25 * ex, ly = 0.25 * sy + 0.5 * my + 0.25 * ey;
          const open = e.open_count > 0;
          const label = formatMinorShort(e.total_minor);
          const key = edgeKey(e);
          const on = edgeOn(e), dim = edgeDim(e);
          return (
            <g key={key} className="cursor-pointer transition-opacity duration-150" tabIndex={0}
              aria-label={`${byId.get(e.payer_bank_id)?.bank_code} pays ${byId.get(e.payee_bank_id)?.bank_code}: ${label}`}
              onMouseEnter={() => setHover({ kind: "edge", key })} onMouseLeave={() => setHover(null)}
              onFocus={() => setHover({ kind: "edge", key })} onBlur={() => setHover(null)}>
              <path d={`M${sx},${sy} Q${mx},${my} ${ex},${ey}`} fill="none" stroke="transparent" strokeWidth={12 * s} />
              <path d={`M${sx},${sy} Q${mx},${my} ${ex},${ey}`} fill="none" stroke={open ? OPEN_COLOR : SETTLED_COLOR}
                strokeOpacity={dim ? 0.07 : on ? 0.95 : 0.4} strokeWidth={(0.6 + (e.total_minor / maxEdge) * 2.2) * s * (on ? 1.3 : 1)}
                strokeLinecap="round" strokeDasharray={open ? `${4 * s} ${3 * s}` : undefined}
                markerEnd={on ? `url(#a${open ? "o" : "s"}-${index})` : undefined} />
              {on && (
                <g>
                  <rect x={lx - label.length * 3.1 * s - 5 * s} y={ly - 8.5 * s} width={label.length * 6.2 * s + 10 * s} height={17 * s} rx={8.5 * s} fill="#fbfbfa" stroke="rgba(2,9,7,0.15)" />
                  <text x={lx} y={ly + 3.6 * s} textAnchor="middle" fontSize={10.5 * s} fontWeight="600" fill="#020907" className="tnum">{label}</text>
                </g>
              )}
            </g>
          );
        })}

        {cluster.ids.map((id) => {
          const nd = byId.get(id), p = pos.get(id)!, r = radius(id);
          const short = nd?.insufficient_liquidity;
          // Put the label on the outer side of the bank, away from the middle of the picture.
          const vx = p.x - cxm, vy = p.y - cym, vl = Math.hypot(vx, vy) || 1;
          const cos = vx / vl, sin = vy / vl;
          const vertical = Math.abs(cos) < 0.4;
          const lx = vertical ? p.x : p.x + (cos > 0 ? r + 6 * s : -r - 6 * s);
          const ly = vertical ? p.y + (sin > 0 ? r + 13 * s : -r - 7 * s) : p.y + 4 * s;
          const anchor = vertical ? "middle" : cos > 0 ? "start" : "end";
          const hot = hover?.kind === "node" && hover.id === id;
          return (
            <g key={id} opacity={nodeDim(id) ? 0.3 : 1} className="cursor-pointer transition-opacity duration-150" tabIndex={0}
              aria-label={`${nd?.bank_code}${short ? ", short of liquidity" : ""}`}
              onMouseEnter={() => setHover({ kind: "node", id })} onMouseLeave={() => setHover(null)}
              onFocus={() => setHover({ kind: "node", id })} onBlur={() => setHover(null)}>
              {short && <circle cx={p.x} cy={p.y} r={r + 3.5 * s} fill="none" stroke={SHORT_COLOR} strokeWidth={1.3 * s} strokeDasharray={`${2.5 * s} ${2.5 * s}`} />}
              <circle cx={p.x} cy={p.y} r={r * (hot ? 1.12 : 1)} fill={colour.get(id)} stroke="#fbfbfa" strokeWidth={1.8 * s} />
              {(showLabels || hot) && (
                <text x={lx} y={ly} textAnchor={anchor} fontSize={(wide ? 11.5 : 10.5) * (wide ? s / 1.5 : 1)} fontWeight="600" fill={short ? "#8e3d27" : "#020907"}
                  stroke="#f1f2ee" strokeWidth={3 * (wide ? s / 1.5 : 1)} paintOrder="stroke">{nd?.bank_code ?? "?"}</text>
              )}
            </g>
          );
        })}
      </svg>
    </div>
  );
}

function DetailPanel({ hover, byId, edges }: { hover: Hover; byId: Map<string, NetworkNode>; edges: NetworkEdge[] }) {
  let body: React.ReactNode = <span className="text-ink/45">Hover or focus a bank or a flow to see its details.</span>;
  if (hover?.kind === "node") {
    const n = byId.get(hover.id);
    if (n) {
      body = (
        <div className="flex flex-wrap items-center gap-x-5 gap-y-1">
          <span className="font-semibold">{n.bank_code} <span className="font-normal text-ink/55">{n.name}</span></span>
          <Stat label="Available" value={formatMinor(n.available_balance_minor)} />
          <Stat label={`Open outgoing (${n.open_outgoing_count})`} value={formatMinor(n.open_outgoing_minor)} />
          <Stat label="Open incoming" value={formatMinor(n.open_incoming_minor)} />
          {n.insufficient_liquidity && <span className="rounded-full bg-[#f1d4cb] px-2.5 py-0.5 text-[11px] font-semibold text-clay">Short of liquidity</span>}
        </div>
      );
    }
  } else if (hover?.kind === "edge") {
    const e = edges.find((x) => edgeKey(x) === hover.key);
    if (e) {
      body = (
        <div className="flex flex-wrap items-center gap-x-5 gap-y-1">
          <span className="font-semibold">{byId.get(e.payer_bank_id)?.bank_code} <span className="text-ink/40">→</span> {byId.get(e.payee_bank_id)?.bank_code}</span>
          <Stat label="Flow" value={formatMinor(e.total_minor)} />
          <Stat label="Payments" value={`${e.payment_count} (${e.open_count} open)`} />
        </div>
      );
    }
  }
  return <div className="mt-4 flex min-h-[3.25rem] items-center rounded-2xl bg-white/70 px-4 py-2.5 text-[13px] ring-1 ring-ink/[0.06]" aria-live="polite">{body}</div>;
}

function Stat({ label, value }: { label: string; value: string }) {
  return <span className="text-ink/55">{label} <b className="tnum ml-0.5 font-semibold text-ink">{value}</b></span>;
}

function LegendLine({ color, label, dashed }: { color: string; label: string; dashed?: boolean }) {
  return (
    <span className="inline-flex items-center gap-2">
      <svg width="26" height="8" aria-hidden><line x1="1" y1="4" x2="25" y2="4" stroke={color} strokeWidth="2.6" strokeLinecap="round" strokeDasharray={dashed ? "5 4" : undefined} /></svg>
      {label}
    </span>
  );
}

function LegendDot({ fill, label, ring }: { fill: string; label: string; ring?: boolean }) {
  return (
    <span className="inline-flex items-center gap-2">
      <svg width="16" height="16" aria-hidden>
        {ring && <circle cx="8" cy="8" r="7" fill="none" stroke={fill} strokeWidth="1.3" strokeDasharray="2.5 2.5" />}
        <circle cx="8" cy="8" r="4.5" fill={fill} />
      </svg>
      {label}
    </span>
  );
}
