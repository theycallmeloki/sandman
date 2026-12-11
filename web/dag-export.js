// Full-DAG PNG export. The viewport is HTML cards plus an SVG edge layer;
// this renders the whole layout to a scalable canvas so the download is not
// limited to what is currently scrolled into view.

const TOP = 46;
const NODE_W = 200;
const NODE_H = 78;

function css(name, fallback) {
  const v = getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  return v || fallback;
}

function shortID(id) {
  if (!id) return "?";
  return String(id).slice(0, 8);
}

function fit(ctx, text, max) {
  text = String(text || "");
  if (ctx.measureText(text).width <= max) return text;
  let lo = 0, hi = text.length;
  while (lo < hi) {
    const mid = Math.ceil((lo + hi) / 2);
    if (ctx.measureText(text.slice(0, mid) + "…").width <= max) lo = mid;
    else hi = mid - 1;
  }
  return text.slice(0, lo) + "…";
}

function roundRect(ctx, x, y, w, h, r) {
  if (ctx.roundRect) { ctx.beginPath(); ctx.roundRect(x, y, w, h, r); return; }
  const rr = Math.min(r, w / 2, h / 2);
  ctx.beginPath();
  ctx.moveTo(x + rr, y);
  ctx.arcTo(x + w, y, x + w, y + h, rr);
  ctx.arcTo(x + w, y + h, x, y + h, rr);
  ctx.arcTo(x, y + h, x, y, rr);
  ctx.arcTo(x, y, x + w, y, rr);
  ctx.closePath();
}

function nodeBorder(n) {
  const state = n.state || "";
  if (state === "failure" || state === "crashed") return "rgba(255,77,94,0.7)";
  if (state === "running") return "rgba(0,255,65,0.6)";
  if (state === "paused" || state === "standby" || state === "queued") return "rgba(255,193,77,0.55)";
  if (n.kind === "repo") return css("--border-dim", "#334155");
  return css("--border", "#263241");
}

export async function downloadDAGPNG(graph, layout) {
  const nodes = layout.nodes || [];
  if (!nodes.length) throw new Error("the DAG is empty");

  const baseW = Math.max(layout.width, 420);
  const baseH = Math.max(layout.height + TOP, 180);
  const scale = Math.max(1, Math.min(3, 16000 / Math.max(baseW, baseH)));

  const canvas = document.createElement("canvas");
  canvas.width = Math.round(baseW * scale);
  canvas.height = Math.round(baseH * scale);
  const ctx = canvas.getContext("2d");
  if (!ctx) throw new Error("canvas is not available");
  ctx.scale(scale, scale);

  const bg = css("--bg", "#0b0f14");
  const panel = css("--panel-solid", "#0f172a");
  const text = css("--text", "#e2e8f0");
  const muted = css("--muted", "#64748b");
  const accent = css("--accent", "#00ff41");

  ctx.fillStyle = bg;
  ctx.fillRect(0, 0, baseW, baseH);

  ctx.fillStyle = text;
  ctx.font = "700 16px ui-sans-serif, system-ui, sans-serif";
  ctx.fillText("Fabric DAG", 18, 28);
  ctx.fillStyle = muted;
  ctx.font = "12px ui-sans-serif, system-ui, sans-serif";
  ctx.fillText(`${graph.nodes.length} nodes · ${graph.edges.length} edges`, 130, 28);

  ctx.save();
  ctx.translate(0, TOP);

  // Edges first, exactly as the SVG layer draws them.
  for (const e of layout.edges || []) {
    const p = new Path2D(e.path);
    ctx.save();
    ctx.strokeStyle = e.type === "output" ? "rgba(0,179,46,0.7)" : css("--border-dim", "#334155");
    ctx.lineWidth = 1.5;
    if (e.type === "output") ctx.setLineDash([5, 5]);
    ctx.stroke(p);
    ctx.restore();
  }

  for (const n of nodes) {
    const radius = n.kind === "repo" ? 16 : 9;
    roundRect(ctx, n.x, n.y, NODE_W, NODE_H, radius);
    ctx.fillStyle = panel;
    ctx.fill();
    ctx.strokeStyle = nodeBorder(n);
    ctx.lineWidth = 1;
    if (n.orphan) ctx.setLineDash([5, 4]);
    ctx.stroke();
    ctx.setLineDash([]);

    ctx.fillStyle = text;
    ctx.font = "700 13px ui-sans-serif, system-ui, sans-serif";
    ctx.fillText(fit(ctx, n.name, NODE_W - 20), n.x + 10, n.y + 22);

    ctx.fillStyle = muted;
    ctx.font = "11px ui-sans-serif, system-ui, sans-serif";
    if (n.kind === "pipeline") {
      ctx.fillText(`pipeline · ${n.state || "unknown"} · v${n.version || "?"}`, n.x + 10, n.y + 42);
      const detail = n.cron ? `cron ${n.cron}` : n.lastJob ? `last ${n.lastJob.state} ${shortID(n.lastJob.id)}` : "no jobs";
      ctx.fillText(fit(ctx, detail, NODE_W - 20), n.x + 10, n.y + 59);
    } else {
      const branches = (n.branches || []).map((b) => `${b.branch}@${shortID(b.head)}`).join(" · ");
      ctx.fillStyle = accent;
      ctx.fillText("repo", n.x + 10, n.y + 42);
      ctx.fillStyle = muted;
      ctx.fillText(fit(ctx, n.orphan ? "orphan" : branches || "no commits", NODE_W - 55), n.x + 10, n.y + 59);
    }
  }
  ctx.restore();

  const blob = await new Promise((resolve, reject) => {
    canvas.toBlob((b) => (b ? resolve(b) : reject(new Error("PNG encoding failed"))), "image/png");
  });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = `sandman-dag-${new Date().toISOString().replace(/[:.]/g, "-")}.png`;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
