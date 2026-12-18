"use client";

import { useMemo, useState } from "react";
import type { NetworkEdge, NetworkNode, NetworkResponse } from "@/lib/api";
import { formatMinor, formatMinorShort } from "@/lib/format";
import { Empty } from "./Card";

const MAX_CLUSTERS = 4;
const VW = 300, VH = 200, CX = VW / 2, CY = 100;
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
      <div className={`grid grid-cols-1 gap-4 sm:grid-cols-2 ${wide ? "xl:grid-cols-3" : ""}`}>
        {shown.map((c, i) => (
          <ClusterView key={c.ids[0]} index={i + 1} cluster={c} byId={byId} maxEdge={maxEdge} hover={hover} setHover={setHover} />
        ))}
      </div>

      <DetailPanel hover={hover} byId={byId} edges={net.edges} />

      <div className="mt-5 flex flex-wrap items-center gap-x-6 gap-y-2.5 border-t border-ink/[0.07] pt-4 text-xs text-ink/65">
        <LegendLine color={SETTLED_COLOR} label="Settled flow" />
        <LegendLine color={OPEN_COLOR} label="Open payments" dashed />
        <LegendDot fill="#020907" label="Bank" />
        <LegendDot fill={SHORT_COLOR} ring label="Short of liquidity" />
        <span className="text-ink/45 sm:ml-auto">
          {shown.length} largest of {clusters.length} clusters · {shortInShown} banks short · line width = amount
        </span>
      </div>
      <p className="mt-2 text-[11px] leading-relaxed text-ink/40">{`Potential exposure only: a path shows where a delay could spread, not a proven dependency.`}</p>
    </div>
  );
}

function ClusterView({ index, cluster, byId, maxEdge, hover, setHover }: {
  index: number; cluster: Cluster; byId: Map<string, NetworkNode>; maxEdge: number; hover: Hover; setHover: (h: Hover) => void;
}) {
  const n = cluster.ids.length;
  const pos = new Map(cluster.ids.map((id, i) => {
    if (n === 2) return [id, { x: CX + (i === 0 ? -62 : 62), y: CY, a: i === 0 ? Math.PI : 0 }];
    const a = (i / n) * Math.PI * 2 - Math.PI / 2;
    const r = n === 3 ? 56 : 60;
    return [id, { x: CX + r * 1.1 * Math.cos(a), y: CY + r * Math.sin(a), a }];
  }));
  const flow = new Map<string, number>();
  for (const e of cluster.edges) {
    flow.set(e.payer_bank_id, (flow.get(e.payer_bank_id) ?? 0) + e.total_minor);
    flow.set(e.payee_bank_id, (flow.get(e.payee_bank_id) ?? 0) + e.total_minor);
  }
  const maxFlow = Math.max(...flow.values());
  const radius = (id: string) => 8 + 6 * Math.sqrt((flow.get(id) ?? 0) / maxFlow);

  const touches = (e: NetworkEdge, id: string) => e.payer_bank_id === id || e.payee_bank_id === id;
  const edgeDim = (e: NetworkEdge) =>
    hover?.kind === "node" ? !touches(e, hover.id) : hover?.kind === "edge" ? hover.key !== edgeKey(e) : false;
  const nodeDim = (id: string) => {
    if (hover?.kind === "node") return hover.id !== id && !cluster.edges.some((e) => touches(e, hover.id) && touches(e, id));
    if (hover?.kind === "edge") return !hover.key.split(">").includes(id);
    return false;
  };

  return (
    <div className="rounded-[20px] border border-ink/[0.06] bg-sage/[0.22] p-3.5 transition-colors hover:bg-sage/[0.32]">
      <div className="flex items-baseline justify-between text-[11px]">
        <span className="font-semibold uppercase tracking-wider text-ink/55">Cluster {index}</span>
        <span className="tnum text-ink/45">{n} banks · {formatMinorShort(cluster.total)}</span>
      </div>
      <svg viewBox={`0 0 ${VW} ${VH}`} className="mt-1 block w-full" role="group" aria-label={`Payment cluster ${index}`}>
        <defs>
          <marker id={`ao-${index}`} viewBox="0 0 10 10" refX="8" refY="5" markerUnits="userSpaceOnUse" markerWidth="9" markerHeight="9" orient="auto"><path d="M0 1L10 5L0 9z" fill={OPEN_COLOR} /></marker>
          <marker id={`as-${index}`} viewBox="0 0 10 10" refX="8" refY="5" markerUnits="userSpaceOnUse" markerWidth="9" markerHeight="9" orient="auto"><path d="M0 1L10 5L0 9z" fill={SETTLED_COLOR} /></marker>
        </defs>

        {cluster.edges.map((e) => {
          const a = pos.get(e.payer_bank_id)!, b = pos.get(e.payee_bank_id)!;
          const dx = b.x - a.x, dy = b.y - a.y, dist = Math.hypot(dx, dy) || 1;
          const ux = dx / dist, uy = dy / dist;
          // bend to the right of travel, so A→B and B→A separate
          const bend = Math.min(dist * 0.2, 28);
          const mx = (a.x + b.x) / 2 - uy * bend, my = (a.y + b.y) / 2 + ux * bend;
          const sx = a.x + ux * (radius(e.payer_bank_id) + 3), sy = a.y + uy * (radius(e.payer_bank_id) + 3);
          const ex = b.x - ux * (radius(e.payee_bank_id) + 7), ey = b.y - uy * (radius(e.payee_bank_id) + 7);
          const lx = 0.25 * sx + 0.5 * mx + 0.25 * ex, ly = 0.25 * sy + 0.5 * my + 0.25 * ey;
          const open = e.open_count > 0;
          const label = formatMinorShort(e.total_minor);
          const key = edgeKey(e);
          const active = hover?.kind === "edge" && hover.key === key;
          return (
            <g key={key} opacity={edgeDim(e) ? 0.18 : 1} className="cursor-pointer transition-opacity duration-150"
              tabIndex={0} aria-label={`${byId.get(e.payer_bank_id)?.bank_code} pays ${byId.get(e.payee_bank_id)?.bank_code}: ${label}`}
              onMouseEnter={() => setHover({ kind: "edge", key })} onMouseLeave={() => setHover(null)}
              onFocus={() => setHover({ kind: "edge", key })} onBlur={() => setHover(null)}>
              <path d={`M${sx},${sy} Q${mx},${my} ${ex},${ey}`} fill="none" stroke="transparent" strokeWidth={16} />
              <path d={`M${sx},${sy} Q${mx},${my} ${ex},${ey}`} fill="none" stroke={open ? OPEN_COLOR : SETTLED_COLOR}
                strokeWidth={(1.6 + (e.total_minor / maxEdge) * 3.6) * (active ? 1.25 : 1)} strokeLinecap="round"
                strokeDasharray={open ? "6 4" : undefined} markerEnd={`url(#a${open ? "o" : "s"}-${index})`} />
              <rect x={lx - label.length * 3.2 - 5} y={ly - 8.5} width={label.length * 6.4 + 10} height={17} rx={8.5} fill="#fbfbfa" stroke="rgba(2,9,7,0.12)" />
              <text x={lx} y={ly + 3.5} textAnchor="middle" fontSize="10.5" fontWeight="600" fill="#020907" className="tnum">{label}</text>
            </g>
          );
        })}

        {cluster.ids.map((id) => {
          const nd = byId.get(id), p = pos.get(id)!, r = radius(id);
          const short = nd?.insufficient_liquidity;
          const cos = Math.cos(p.a), sin = Math.sin(p.a);
          const vertical = n === 2 || Math.abs(cos) < 0.35;
          const lx = vertical ? p.x : p.x + (cos > 0 ? r + 12 : -r - 12);
          const ly = n === 2 ? p.y + r + 17 : vertical ? p.y + (sin > 0 ? r + 17 : -r - 9) : p.y + 4;
          const anchor = vertical ? "middle" : cos > 0 ? "start" : "end";
          return (
            <g key={id} opacity={nodeDim(id) ? 0.3 : 1} className="cursor-pointer transition-opacity duration-150" tabIndex={0}
              aria-label={`${nd?.bank_code}${short ? ", short of liquidity" : ""}`}
              onMouseEnter={() => setHover({ kind: "node", id })} onMouseLeave={() => setHover(null)}
              onFocus={() => setHover({ kind: "node", id })} onBlur={() => setHover(null)}>
              {short && <circle cx={p.x} cy={p.y} r={r + 5} fill="none" stroke={SHORT_COLOR} strokeWidth={1.5} strokeDasharray="3 3" />}
              <circle cx={p.x} cy={p.y} r={r} fill={short ? SHORT_COLOR : "#020907"} stroke="#fbfbfa" strokeWidth={2.5} />
              <text x={lx} y={ly} textAnchor={anchor} fontSize={(nd?.bank_code.length ?? 0) > 7 ? 10.5 : 12} fontWeight="600" fill={short ? "#8e3d27" : "#020907"}>{nd?.bank_code ?? "?"}</text>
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
